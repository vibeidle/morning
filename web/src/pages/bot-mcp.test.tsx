// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DeleteMCPServerDialog } from "@/components/mcp/delete-dialog";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { TooltipProvider } from "@/components/ui/menu";
import { ApiError, client, type Automation, type Bot, type MCPServer, type MCPServerDetail } from "@/lib/api";
import { automationDetailQuery, automationKeys } from "@/lib/automations";
import { botKeys, useBot } from "@/lib/bots";
import { events } from "@/lib/events";
import { mcpKeys } from "@/lib/mcp";
import { chooseLocale } from "@/locales/locale-state";
import { mcpText } from "@/locales/mcp";
import BotDetailPage from "@/pages/bot-detail";
import BotMCPPage from "@/pages/bot-mcp";
import BotNewPage from "@/pages/bot-new";
import { setPromptEditorText } from "@/test/prompt-editor";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: true,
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
  Element.prototype.scrollIntoView = (() => {}) as typeof Element.prototype.scrollIntoView;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

const kbServer: MCPServer = {
  id: "mcp_kb",
  slug: "kb",
  name: "企业知识库",
  description: "内部知识库",
  url: "https://kb.example.com/mcp",
  headers: {},
  mode: "enabled",
  toolCount: 2,
  onDemandToolCount: 1,
  toolOverrideCount: 1,
  resourcesSupported: true,
  resourceCount: 2,
  resourceTemplateCount: 0,
  referenceCount: 0,
  timeoutSeconds: 60,
  configVersion: 1,
  lastSyncedAt: "2026-12-25T10:00:00Z",
  createdAt: "2026-12-20T00:00:00Z",
  updatedAt: "2026-12-25T10:00:00Z",
};

const kbDetail: MCPServerDetail = {
  ...kbServer,
  toolModes: { doc_write: "on_demand" },
  tools: [
    { name: "kb_search", title: "Search KB", description: "Search docs", effectiveMode: "enabled", readOnlyHint: true },
    { name: "doc_write", title: "Write Doc", description: "Write doc", effectiveMode: "on_demand", overrideMode: "on_demand" },
  ],
  resources: [],
  resourceTemplates: [],
  bots: [],
  automations: [],
};

const ticketServer: MCPServer = {
  id: "mcp_tickets",
  slug: "tickets",
  name: "客户工单系统",
  description: "工单查询与创建",
  url: "https://tickets.example.com/mcp",
  headers: {},
  mode: "on_demand",
  toolCount: 3,
  onDemandToolCount: 2,
  toolOverrideCount: 1,
  resourcesSupported: true,
  resourceCount: 1,
  resourceTemplateCount: 1,
  referenceCount: 1,
  timeoutSeconds: 60,
  configVersion: 2,
  lastSyncedAt: "2026-12-25T10:00:00Z",
  createdAt: "2026-12-20T00:00:00Z",
  updatedAt: "2026-12-25T10:00:00Z",
};

const ticketDetail: MCPServerDetail = {
  ...ticketServer,
  toolModes: { ticket_delete: "disabled" },
  tools: [
    { name: "ticket_search", title: "Search tickets", description: "Find tickets", effectiveMode: "on_demand", readOnlyHint: true },
    { name: "ticket_create", title: "Create ticket", description: "Open ticket", effectiveMode: "on_demand" },
    { name: "ticket_delete", title: "Delete ticket", description: "Remove ticket", effectiveMode: "disabled", overrideMode: "disabled" },
  ],
  resources: [],
  resourceTemplates: [],
  bots: [],
  automations: [],
};

const unsyncedServer: MCPServer = {
  id: "mcp_unsynced",
  slug: "crm",
  name: "客户 CRM",
  description: "未同步服务器",
  url: "https://crm.example.com/mcp",
  headers: {},
  mode: "on_demand",
  toolCount: 0,
  onDemandToolCount: 0,
  toolOverrideCount: 0,
  resourcesSupported: false,
  resourceCount: 0,
  resourceTemplateCount: 0,
  referenceCount: 1,
  timeoutSeconds: 60,
  configVersion: 3,
  lastSyncedAt: "",
  createdAt: "2026-12-20T00:00:00Z",
  updatedAt: "2026-12-25T10:00:00Z",
};

const unsyncedDetail: MCPServerDetail = {
  ...unsyncedServer,
  toolModes: {},
  tools: [],
  resources: [],
  resourceTemplates: [],
  bots: [],
  automations: [],
};

function makeBot(overrides: Partial<Bot> = {}): Bot {
  return {
    id: "bot_cs",
    slug: "customer-support",
    name: "客户支持",
    description: "负责跟进重点客户",
    avatar: "emerald",
    enabled: true,
    model: "",
    soulPath: "/bots/customer-support/SOUL",
    automationCount: 1,
    mcpBindings: [],
    createdAt: "2026-12-20T00:00:00Z",
    updatedAt: "2026-12-25T10:00:00Z",
    ...overrides,
  };
}

function renderApp(initialUrl: string) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { id: "u1", username: "admin", admin: true });

  function Shell() {
    const [host, setHost] = useState<HTMLDivElement | null>(null);
    return (
      <DialogPrimitive.Root>
        <div className="flex h-[900px] w-[1440px] flex-col">
          <PageHeaderFrame setHost={setHost} />
          <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
            <HeaderLocation.Provider value={host}>
              <Outlet />
            </HeaderLocation.Provider>
          </div>
        </div>
      </DialogPrimitive.Root>
    );
  }

  const root = createRootRoute({ component: Shell });
  const app = createRoute({ getParentRoute: () => root, id: "app", component: Outlet });
  const botsRoute = createRoute({ getParentRoute: () => app, path: "/bots", component: () => <div>BotsList</div> });
  const botNewRoute = createRoute({ getParentRoute: () => app, path: "/bots/new", component: BotNewPage });
  const botDetailRoute = createRoute({
    getParentRoute: () => app,
    path: "/bots/$botID",
    validateSearch: (s: Record<string, unknown>) => ({
      filter: typeof s.filter === "string" ? s.filter : undefined,
      q: typeof s.q === "string" ? s.q : undefined,
    }),
    component: BotDetailPage,
  });
  const botMCPRoute = createRoute({
    getParentRoute: () => app,
    path: "/bots/$botID/mcp",
    component: BotMCPPage,
  });
  const mcpListRoute = createRoute({
    getParentRoute: () => app,
    path: "/ai/mcp",
    component: () => <div data-testid="mcp-list-page">MCPList</div>,
  });
  const mcpDetailRoute = createRoute({
    getParentRoute: () => app,
    path: "/ai/mcp/$serverID",
    component: () => <div>MCPDetail</div>,
  });
  const automationsRoute = createRoute({ getParentRoute: () => app, path: "/automations", component: () => <div>Automations</div> });
  const automationDetailRoute = createRoute({ getParentRoute: () => app, path: "/automations/$automationID", component: () => <div>AutoDetail</div> });
  const automationNewRoute = createRoute({ getParentRoute: () => app, path: "/automations/new", component: () => <div>AutoNew</div> });
  const attentionRoute = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div>Attention</div> });
  const outboxRoute = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div>Outbox</div> });
  const runsRoute = createRoute({ getParentRoute: () => app, path: "/runs", component: () => <div>Runs</div> });
  const eventsRoute = createRoute({ getParentRoute: () => app, path: "/events", component: () => <div>Events</div> });
  const workspaceRoute = createRoute({ getParentRoute: () => app, path: "/workspace", component: () => <div>Workspace</div> });
  const assistantRoute = createRoute({ getParentRoute: () => app, path: "/assistant", component: () => <div>Assistant</div> });

  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([
        botsRoute,
        botNewRoute,
        botDetailRoute,
        botMCPRoute,
        mcpListRoute,
        mcpDetailRoute,
        automationsRoute,
        automationDetailRoute,
        automationNewRoute,
        attentionRoute,
        outboxRoute,
        runsRoute,
        eventsRoute,
        workspaceRoute,
        assistantRoute,
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [initialUrl] }),
  });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );

  return { view, router, queryClient };
}

describe("Bot MCP detail, full-page binding (/bots/$botID/mcp), and BotNew collapsible", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("U-16 & U-13: navigates from Bot detail Manage bindings to full-page /bots/$botID/mcp, binds on-demand tool from enabled server, saves via PATCH, and returns to Bot detail", async () => {
    let currentBot = makeBot({
      mcpBindings: [{ serverID: "mcp_tickets", allTools: true }],
    });
    const patchCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [currentBot] });
      if (path === "/api/v1/bots/{botID}") return ok(currentBot);
      if (path === "/api/v1/automations") {
        return ok({
          items: [{ id: "auto_1", name: "客户群自动答复", botID: "bot_cs", enabled: true }],
          pagination: {},
        });
      }
      if (path === "/api/v1/runs") return ok({ runs: [], queued: [], items: [], pagination: {} });
      if (path === "/api/v1/workspace/files") return ok({ id: "ws_1", path: "/bots/customer-support/SOUL", kind: "document", etag: "e1", content: "# 客户支持" });
      if (path === "/api/v1/workspace/files/list") return ok([]);
      if (path === "/api/v1/mcp-servers") return ok({ items: [kbServer, ticketServer] });
      if (path === "/api/v1/mcp-servers/{id}") {
        const id = init?.params?.path?.id;
        return ok(id === "mcp_kb" ? kbDetail : ticketDetail);
      }
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PATCH").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      patchCalls.push({ path, body: init?.body });
      currentBot = {
        ...currentBot,
        mcpBindings: (init?.body?.mcpBindings as Bot["mcpBindings"]) ?? currentBot.mcpBindings,
        updatedAt: "2026-12-26T00:00:00Z",
      };
      return ok(currentBot);
    }) as never);

    const { router } = renderApp("/bots/bot_cs");

    const mcpSection = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-mcp-section]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(await within(mcpSection).findByText("企业知识库")).toBeTruthy();
    expect(within(mcpSection).getByText("客户工单系统")).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();

    fireEvent.click(within(mcpSection).getByRole("link", { name: new RegExp(mcpText.manageBindings) }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_cs/mcp"));
    expect(screen.queryByRole("dialog")).toBeNull();

    const summary = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-mcp-binding-summary]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(summary).getByText("客户群自动答复")).toBeTruthy();

    const addBtn = screen.getByRole("button", { name: new RegExp(mcpText.bindingAddServer) });
    fireEvent.pointerDown(addBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: /企业知识库/ }));

    const kbCard = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-mcp-binding-card="mcp_kb"]');
      expect(el).not.toBeNull();
      return el!;
    });
    fireEvent.click(within(kbCard).getByRole("radio", { name: mcpText.bindingScopeSelected }));
    expect(await within(kbCard).findByText("doc_write")).toBeTruthy();
    expect(within(kbCard).queryByText("kb_search")).toBeNull();

    fireEvent.click(within(kbCard).getByRole("checkbox"));
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));

    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0]).toEqual({
      path: "/api/v1/bots/{botID}",
      body: {
        mcpBindings: [
          { serverID: "mcp_tickets", allTools: true },
          { serverID: "mcp_kb", allTools: false, tools: ["doc_write"] },
        ],
      },
    });
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_cs"));
  });

  it("U-5 & U-12: displays stale and server-disabled bound tools without blocking model edit on Bot detail or saving on /bots/$botID/mcp", async () => {
    const staleBot = makeBot({
      mcpBindings: [
        { serverID: "mcp_tickets", allTools: false, tools: ["old_renamed_tool", "ticket_delete", "ticket_search"] },
      ],
    });
    const patchCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [staleBot] });
      if (path === "/api/v1/bots/{botID}") return ok(staleBot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ runs: [], queued: [], items: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [{ info: { id: "fast-model", name: "Fast Model" } }] });
      if (path === "/api/v1/workspace/files") return ok({ id: "ws_1", path: "/bots/customer-support/SOUL", kind: "document", etag: "e1", content: "# 客户支持" });
      if (path === "/api/v1/workspace/files/list") return ok([]);
      if (path === "/api/v1/mcp-servers") return ok({ items: [ticketServer] });
      if (path === "/api/v1/mcp-servers/{id}") {
        return ok(init?.params?.path?.id === "mcp_tickets" ? ticketDetail : kbDetail);
      }
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PATCH").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      patchCalls.push(init?.body ?? {});
      return ok({ ...staleBot, ...(init?.body ?? {}) });
    }) as never);

    const { router } = renderApp("/bots/bot_cs");
    const mcpSection = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-mcp-section]");
      expect(el).not.toBeNull();
      return el!;
    });
    await waitFor(() => expect(mcpSection.textContent).toContain(mcpText.toolStatusStale));
    expect(mcpSection.textContent).toContain(mcpText.toolStatusDisabledOnServer);

    fireEvent.pointerDown(screen.getByRole("button", { name: "页面操作" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "编辑资料" }));
    const editDialog = await screen.findByRole("dialog");
    const modelTrigger = within(editDialog).getByLabelText("默认模型") as HTMLButtonElement;
    await waitFor(() => expect(modelTrigger.disabled).toBe(false));
    fireEvent.click(modelTrigger);
    fireEvent.click(await screen.findByRole("option", { name: /Fast Model/ }));
    fireEvent.click(within(editDialog).getByRole("button", { name: "保存" }));
    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0]).toEqual({ model: "fast-model" });

    await router.navigate({ to: "/bots/$botID/mcp", params: { botID: "bot_cs" } });
    const card = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-mcp-binding-card="mcp_tickets"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(await within(card).findByText("old_renamed_tool")).toBeTruthy();
    expect(within(card).getByText(mcpText.toolStatusStale)).toBeTruthy();
    expect(within(card).getByText("ticket_delete")).toBeTruthy();
    expect(within(card).getByText(mcpText.toolStatusDisabledOnServer)).toBeTruthy();

    fireEvent.click(within(card).getByRole("checkbox", { name: /ticket_create/ }));
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));

    await waitFor(() => expect(patchCalls).toHaveLength(2));
    expect(patchCalls[1]).toEqual({
      mcpBindings: [
        {
          serverID: "mcp_tickets",
          allTools: false,
          tools: ["old_renamed_tool", "ticket_delete", "ticket_search", "ticket_create"],
        },
      ],
    });
  });

  it("U-6: shows unsynced verification notice without marking bound tools as stale when server lastSyncedAt is empty", async () => {
    const bot = makeBot({
      mcpBindings: [{ serverID: "mcp_unsynced", allTools: false, tools: ["crm_lookup"] }],
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots/{botID}") return ok(bot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/mcp-servers") return ok({ items: [unsyncedServer] });
      if (path === "/api/v1/mcp-servers/{id}") return ok(unsyncedDetail);
      return ok({ items: [] });
    }) as never);

    renderApp("/bots/bot_cs/mcp");
    const card = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-mcp-binding-card="mcp_unsynced"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(card).getByText(mcpText.bindingServerUnsyncedNotice)).toBeTruthy();
    expect(within(card).getByText("crm_lookup")).toBeTruthy();
    expect(within(card).queryByText(mcpText.toolStatusStale)).toBeNull();
  });

  it("U-15: guards unsaved edits on /bots/$botID/mcp with DirtyLeaveDialog when canceling or navigating back", async () => {
    const bot = makeBot({ mcpBindings: [{ serverID: "mcp_tickets", allTools: true }] });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots/{botID}") return ok(bot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/mcp-servers") return ok({ items: [ticketServer] });
      if (path === "/api/v1/mcp-servers/{id}") return ok(ticketDetail);
      return ok({ items: [] });
    }) as never);

    const { router } = renderApp("/bots/bot_cs/mcp");
    const card = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-mcp-binding-card="mcp_tickets"]');
      expect(el).not.toBeNull();
      return el!;
    });

    fireEvent.click(within(card).getByRole("button", { name: new RegExp(mcpText.bindingRemoveServer) }));
    fireEvent.click(screen.getByRole("button", { name: "取消" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain(mcpText.discardFormTitle);
    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(router.state.location.pathname).toBe("/bots/bot_cs/mcp");

    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    const dialog2 = await screen.findByRole("alertdialog");
    fireEvent.click(within(dialog2).getByRole("button", { name: "放弃并离开" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_cs"));
  });

  it("redirects plugin-managed Bot from /bots/$botID/mcp back to /bots/$botID and hides MCP section on Bot detail", async () => {
    const pluginBot = makeBot({
      id: "bot_plugin_1",
      name: "插件助手",
      ownerPlugin: "acme-plugin",
      soul: "# 插件助手",
      soulPath: "",
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [pluginBot] });
      if (path === "/api/v1/bots/{botID}") return ok(pluginBot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ runs: [], queued: [], items: [], pagination: {} });
      if (path === "/api/v1/plugins/{name}") {
        return ok({
          name: "acme-plugin",
          title: "Acme Plugin",
          enabled: true,
          documents: [],
          tools: [],
          skills: [],
          hooks: [],
          standaloneRules: [],
          automationGroups: [],
        });
      }
      if (path === "/api/v1/mcp-servers") return ok({ items: [kbServer, ticketServer] });
      return ok({ items: [] });
    }) as never);

    const { router } = renderApp("/bots/bot_plugin_1/mcp");
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_plugin_1"));
    const article = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-detail-article]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(article.textContent).toContain("插件助手");
    expect(document.querySelector("[data-bot-mcp-section]")).toBeNull();
  });

  it("shows clean empty state with /ai/mcp link when zero bindable servers exist", async () => {
    const bot = makeBot({ mcpBindings: [] });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots/{botID}") return ok(bot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/mcp-servers") return ok({ items: [] });
      return ok({ items: [] });
    }) as never);

    renderApp("/bots/bot_cs/mcp");
    const empty = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-mcp-empty]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(empty).getByText(mcpText.bindingNoBindableServers)).toBeTruthy();
    expect(within(empty).getByRole("link", { name: mcpText.manageServers }).getAttribute("href")).toBe("/ai/mcp");
  });

  it("BotNewPage renders default-collapsed optional MCP section only when bindable servers exist and passes mcpBindings on create", async () => {
    const postCalls: Array<{ body?: Record<string, unknown> }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/mcp-servers") return ok({ items: [ticketServer] });
      if (path === "/api/v1/mcp-servers/{id}") return ok(ticketDetail);
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      postCalls.push({ body: init?.body });
      return ok(makeBot({ name: String(init?.body?.name ?? ""), mcpBindings: init?.body?.mcpBindings as Bot["mcpBindings"] }));
    }) as never);

    renderApp("/bots/new");
    const section = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-new-mcp]");
      expect(el).not.toBeNull();
      return el!;
    });
    const details = section.querySelector("details")!;
    expect(details.open).toBe(false);
    expect(section.textContent).toContain("外部 MCP 工具（可选）");
    expect(section.textContent).toContain("未配置");

    fireEvent.click(details.querySelector("summary")!);
    const addBtn = await within(section).findByRole("button", { name: new RegExp(mcpText.bindingAddServer) });
    fireEvent.pointerDown(addBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: /客户工单系统/ }));
    expect(section.textContent).toContain("已绑定 1 个服务器");

    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "工单助手" } });
    await setPromptEditorText(await screen.findByLabelText(/介绍/), "跟进重点客户工单");
    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));

    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body).toMatchObject({
      name: "工单助手",
      mcpBindings: [{ serverID: "mcp_tickets", allTools: true }],
    });
  });

  it("M7: force delete in DeleteMCPServerDialog invalidates and refetches cached Bot and Automation details, and saving Bot MCP bindings invalidates mcpKeys.all()", async () => {
    let forceDeleted = false;
    let botFetchCount = 0;
    let autoFetchCount = 0;
    const initialBot = makeBot({
      id: "bot_cs",
      mcpBindings: [{ serverID: "mcp_tickets", allTools: true }],
    });
    const unboundBot = makeBot({
      id: "bot_cs",
      mcpBindings: [],
      updatedAt: "2026-12-26T01:00:00Z",
    });
    const initialAuto = {
      id: "auto_1",
      name: "工单巡检",
      trigger: "manual",
      enabled: true,
      action: { kind: "agent", prompt: "巡检" },
      mcpBindings: [{ serverID: "mcp_tickets", allTools: true }],
    } as unknown as Automation;
    const unboundAuto = {
      ...initialAuto,
      mcpBindings: [],
    } as unknown as Automation;

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots/{botID}") {
        botFetchCount += 1;
        return ok(forceDeleted ? unboundBot : initialBot);
      }
      if (path === "/api/v1/automations/{automationID}") {
        autoFetchCount += 1;
        return ok(forceDeleted ? unboundAuto : initialAuto);
      }
      if (path === "/api/v1/mcp-servers") return ok({ items: forceDeleted ? [] : [ticketServer] });
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "DELETE").mockImplementation((async (_path: string, init?: { params?: { query?: { force?: boolean } } }) => {
      if (!init?.params?.query?.force) {
        throw new ApiError(409, "conflict", "", {
          botIDs: ["bot_cs"],
          automationIDs: ["auto_1"],
          bots: [{ id: "bot_cs", name: "客户支持", allTools: true }],
          automations: [{ id: "auto_1", name: "工单巡检", allTools: true }],
        });
      }
      forceDeleted = true;
      return ok({});
    }) as never);

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(botKeys.detail("bot_cs"), initialBot);
    queryClient.setQueryData(automationKeys.detail("auto_1"), initialAuto);

    function Harness() {
      const [open, setOpen] = useState(true);
      const botQ = useBot("bot_cs", true);
      const autoQ = useQuery({ ...automationDetailQuery("auto_1"), staleTime: 15_000 });
      return (
        <div>
          <span data-testid="bot-bind-count">{botQ.data?.mcpBindings?.length ?? 0}</span>
          <span data-testid="auto-bind-count">{autoQ.data?.mcpBindings?.length ?? 0}</span>
          <DeleteMCPServerDialog
            server={{ id: ticketServer.id, name: ticketServer.name }}
            open={open}
            onOpenChange={setOpen}
            onDeleted={() => {}}
          />
        </div>
      );
    }

    render(
      <QueryClientProvider client={queryClient}>
        <Harness />
      </QueryClientProvider>,
    );

    expect(screen.getByTestId("bot-bind-count").textContent).toBe("1");
    expect(screen.getByTestId("auto-bind-count").textContent).toBe("1");

    fireEvent.click(screen.getByRole("button", { name: mcpText.deleteConfirmButton }));
    const forceBtn = await screen.findByRole("button", { name: mcpText.deleteForceConfirmButton });
    fireEvent.click(forceBtn);

    await waitFor(() => expect(screen.getByTestId("bot-bind-count").textContent).toBe("0"));
    await waitFor(() => expect(screen.getByTestId("auto-bind-count").textContent).toBe("0"));
    expect(botFetchCount).toBeGreaterThanOrEqual(1);
    expect(autoFetchCount).toBeGreaterThanOrEqual(1);

    cleanup();
    vi.restoreAllMocks();
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});

    let currentBot = makeBot({ mcpBindings: [{ serverID: "mcp_tickets", allTools: true }] });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [currentBot] });
      if (path === "/api/v1/bots/{botID}") return ok(currentBot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ runs: [], queued: [], items: [], pagination: {} });
      if (path === "/api/v1/workspace/files") return ok({ id: "ws_1", path: "/bots/customer-support/SOUL", kind: "document", etag: "e1", content: "# 客户支持" });
      if (path === "/api/v1/workspace/files/list") return ok([]);
      if (path === "/api/v1/mcp-servers") return ok({ items: [ticketServer] });
      if (path === "/api/v1/mcp-servers/{id}") return ok(ticketDetail);
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "PATCH").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      currentBot = {
        ...currentBot,
        mcpBindings: (init?.body?.mcpBindings as Bot["mcpBindings"]) ?? [],
        updatedAt: "2026-12-26T02:00:00Z",
      };
      return ok(currentBot);
    }) as never);

    const { queryClient: appQC } = renderApp("/bots/bot_cs/mcp");
    const invalidateSpy = vi.spyOn(appQC, "invalidateQueries");
    const card = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-mcp-binding-card="mcp_tickets"]');
      expect(el).not.toBeNull();
      return el!;
    });
    fireEvent.click(within(card).getByRole("button", { name: new RegExp(mcpText.bindingRemoveServer) }));
    fireEvent.click(screen.getByRole("button", { name: /保存/ }));

    await waitFor(() =>
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: mcpKeys.all() }),
    );
  });

  it.each(["zh-Hans", "en"] as const)("M11: BotDetailContent distinguishes maybe_stale from stale on 500-tool snapshot cap (%s)", async (locale) => {
    chooseLocale(locale);
    const largeServer: MCPServer = {
      ...ticketServer,
      id: "mcp_huge",
      slug: "huge",
      name: "Huge MCP",
      toolCount: 500,
      onDemandToolCount: 500,
      toolOverrideCount: 0,
    };
    const largeDetail: MCPServerDetail = {
      ...largeServer,
      toolModes: {},
      tools: Array.from({ length: 500 }, (_, idx) => ({
        name: `tool_${idx + 1}`,
        title: `Tool ${idx + 1}`,
        description: "Cached tool",
        effectiveMode: "on_demand",
      })),
      resources: [],
      resourceTemplates: [],
      bots: [],
      automations: [],
    };
    const bot = makeBot({
      mcpBindings: [{ serverID: "mcp_huge", allTools: false, tools: ["tool_501"] }],
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot] });
      if (path === "/api/v1/bots/{botID}") return ok(bot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ runs: [], queued: [], items: [], pagination: {} });
      if (path === "/api/v1/workspace/files") return ok({ id: "ws_1", path: "/bots/customer-support/SOUL", kind: "document", etag: "e1", content: "# 客户支持" });
      if (path === "/api/v1/workspace/files/list") return ok([]);
      if (path === "/api/v1/mcp-servers") return ok({ items: [largeServer] });
      if (path === "/api/v1/mcp-servers/{id}") return ok(largeDetail);
      return ok({ items: [] });
    }) as never);

    renderApp("/bots/bot_cs");
    const mcpSection = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-mcp-section]");
      expect(el).not.toBeNull();
      return el!;
    });

    await waitFor(() => expect(mcpSection.textContent).toContain(mcpText.toolStatusMaybeStale));
    if (locale === "en") {
      expect(mcpSection.textContent).toContain("May no longer be available");
      expect(mcpSection.textContent).not.toContain("No longer available");
    } else {
      expect(mcpSection.textContent).toContain("1 个工具可能已失效");
      expect(mcpSection.textContent).not.toContain("1 个工具已失效");
    }
  });
});
