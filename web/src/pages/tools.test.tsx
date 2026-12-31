// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { events, type CloudEvent } from "@/lib/events";
import { automationsText } from "@/locales/automations";
import { channelsText } from "@/locales/channels";
import { chooseLocale } from "@/locales/locale-state";
import { toolsChinese, toolsEnglish } from "@/locales/tools";
import {
  BuiltinToolDetailPage,
  ChannelToolDetailPage,
  CustomToolDetailPage,
  MCPToolDetailPage,
  PluginToolDetailPage,
} from "./tool-detail";
import { ToolEditPage, ToolNewPage } from "./tool-form";
import ToolsPage from "./tools";

vi.hoisted(() => {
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
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});
beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => { cleanup(); vi.restoreAllMocks(); });
const ok = (data: unknown, headers?: Record<string, string>) =>
  ({ data: { code: "ok", data }, response: new Response(null, { headers }) }) as never;

const ALL_23_DOMAINS = [
  "doc", "table", "inbox", "channel", "local_agent", "message", "identity", "directory",
  "outbox", "file", "plugin", "automation", "run", "analyze", "model", "skill",
  "httptool", "storage", "apikey", "remote", "webhook", "system", "chat",
];

const getSourceTab = (label: string, groupLabel = toolsChinese.sourceFilter) =>
  within(screen.getByRole("group", { name: groupLabel })).getByRole("button", { name: new RegExp(`^${label}`) });

function mountToolsRouter(initialEntry = "/ai/tools", principal?: Record<string, unknown>) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (principal) {
    query.setQueryData(["me"], principal);
  }
  const root = createRootRoute({ component: Outlet });
  const toolsRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools",
    validateSearch: (s: Record<string, unknown>) => ({
      channel: typeof s.channel === "string" ? s.channel : undefined,
    }),
    component: ToolsPage,
  });
  const toolNewRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools/new",
    component: ToolNewPage,
  });
  const toolChannelDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools/channel/$channelID/$toolName",
    component: ChannelToolDetailPage,
  });
  const toolBuiltinDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools/builtin/$toolID",
    component: BuiltinToolDetailPage,
  });
  const toolCustomDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools/custom/$toolID",
    component: CustomToolDetailPage,
  });
  const toolCustomEditRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools/custom/$toolID/edit",
    component: ToolEditPage,
  });
  const toolPluginDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools/plugin/$pluginName/$toolName",
    component: PluginToolDetailPage,
  });
  const toolMCPDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/tools/mcp/$serverID/$toolName",
    component: MCPToolDetailPage,
  });
  const channelRoute = createRoute({
    getParentRoute: () => root,
    path: "/channels/$channelID",
    component: () => <div>Channel Page</div>,
  });
  const mcpServerRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/mcp/$serverID",
    component: () => <div>MCP Server Page</div>,
  });
  const pluginDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({
      tab: typeof s.tab === "string" ? s.tab : undefined,
      tool: typeof s.tool === "string" ? s.tool : undefined,
    }),
    component: () => <div data-plugin-detail-target="">Plugin Detail Target</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([
      toolsRoute,
      toolNewRoute,
      toolChannelDetailRoute,
      toolBuiltinDetailRoute,
      toolCustomDetailRoute,
      toolCustomEditRoute,
      toolPluginDetailRoute,
      toolMCPDetailRoute,
      channelRoute,
      mcpServerRoute,
      pluginDetailRoute,
    ]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  });
  const rendered = render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { query, router, ...rendered };
}

it("renders concise English copy, keeps built-in collapsed on All, maps all 23 domains, and opens full-page builtin detail", async () => {
  chooseLocale("en");
  expect(toolsEnglish.create).toBe("New tool");
  expect(toolsEnglish.customHttp).toBe("Custom");
  expect(toolsChinese.create).toBe("新建工具");
  expect(toolsChinese.customHttp).toBe("自定义");

  const items = ALL_23_DOMAINS.map((domain) => ({
    id: `${domain}.list`,
    name: `List ${domain}`,
    domain,
    builtin: true,
    chatDirect: false,
    readOnly: true,
  }));
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") return ok({ items, pagination: {} });
    return ok({ items: [], pagination: {} });
  });
  const { query, router, container } = mountToolsRouter("/ai/tools");
  try {
    expect(await screen.findByRole("heading", { name: toolsEnglish.title })).toBeTruthy();
    expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
    expect(container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
    expect(screen.getAllByRole("button", { name: toolsEnglish.create })).toHaveLength(1);
    expect(screen.queryByText(toolsChinese.title)).toBeNull();

    const builtinToggle = await screen.findByRole("button", { name: new RegExp(`^${toolsEnglish.builtin}`), expanded: false });
    expect(builtinToggle).toBeTruthy();
    expect(screen.queryByText("doc.list")).toBeNull();

    fireEvent.click(getSourceTab(toolsEnglish.builtin, toolsEnglish.sourceFilter));
    expect(await screen.findByText("doc.list")).toBeTruthy();

    const readOnlyBadges = screen.getAllByText(toolsEnglish.readOnly);
    expect(readOnlyBadges.length).toBeGreaterThan(0);
    for (const badge of readOnlyBadges) {
      expect(badge.className).not.toContain("success");
    }

    for (const domain of ALL_23_DOMAINS) {
      const toolEl = screen.getByText(`${domain}.list`);
      const section = toolEl.closest("section");
      expect(section).toBeTruthy();
      const heading = within(section!).getByRole("heading", { level: 2 });
      const label = heading.textContent?.trim();
      expect(label).toBeTruthy();
      expect(label).not.toBe(toolsEnglish.builtin);
      expect(label).not.toBe(domain);
      expect(within(section!).queryByRole("button", { expanded: true })).toBeNull();
      expect(within(section!).queryByRole("button", { expanded: false })).toBeNull();
    }

    fireEvent.click(screen.getByText("doc.list"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/tools/builtin/doc.list"));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByRole("heading", { level: 2, name: "List doc" })).toBeTruthy();
  } finally { query.clear(); }
});

it("filters tools by Channel dropdown with full standard + extension tools from GET /api/v1/channels/{channelID}/tools", async () => {
  const builtinItems = [
    { id: "search", name: "Search tools", domain: "discovery", builtin: true, chatDirect: true, readOnly: true },
    { id: "call", name: "Call tool", domain: "discovery", builtin: true, chatDirect: true, readOnly: false },
    { id: "execute", name: "Execute script", domain: "discovery", builtin: true, chatDirect: true, readOnly: false },
    { id: "ask_user", name: "Ask user", domain: "assistant", builtin: true, chatDirect: true, readOnly: true },
    { id: "doc.list", name: "List docs", domain: "doc", description: "List documents", builtin: true, chatDirect: false, readOnly: true },
    { id: "notify_ops", name: "Notify ops", builtin: false, template: "httptool", description: "Webhook call", readOnly: false },
  ];
  const channels = [
    { id: "ch_online", type: "feishu", name: "Work Feishu", online: true },
    { id: "ch_offline", type: "calendar", name: "Personal Calendar", online: false },
  ];
  const channelExtTools = [
    { channelID: "ch_online", name: "feishu.doc_create", title: "Create Feishu Doc", description: "Creates a doc", readOnly: true, online: true },
    { channelID: "ch_offline", name: "calendar.create_event", title: "Create Event", description: "Creates a calendar event", readOnly: false, online: false },
  ];
  const fullFeishuTools = {
    online: true,
    items: [
      { name: "message.send", title: "发送消息", description: "Send a message", readOnly: false, inputSchema: { type: "object", properties: { text: { type: "string" } }, required: ["text"] } },
      { name: "session.list", title: "会话列表", description: "List sessions", readOnly: true },
      { name: "feishu.doc_create", title: "Create Feishu Doc", description: "Creates a doc", readOnly: true },
    ],
  };

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tooltemplates") return ok({ items: [] });
    if (path === "/api/v1/tools") return ok({ items: builtinItems, pagination: {} });
    if (path === "/api/v1/channels") return ok({ items: channels, pagination: {} });
    if (path === "/api/v1/channels/{channelID}") return ok(channels[0]);
    if (path === "/api/v1/channels/{channelID}/tools") return ok(fullFeishuTools);
    if (path === "/api/v1/plugins") return ok({ items: [] });
    if (path === "/api/v1/channeltools") return ok({ items: channelExtTools, pagination: {} });
    return ok({ items: [], pagination: {} });
  });

  const { query, router } = mountToolsRouter("/ai/tools");
  try {
    expect(await screen.findByText("notify_ops")).toBeTruthy();
    expect(await screen.findByText("feishu.doc_create")).toBeTruthy();
    expect(screen.getByText("calendar.create_event")).toBeTruthy();
    for (const metaID of ["search", "call", "execute", "ask_user"]) {
      expect(screen.queryByText(metaID)).toBeNull();
    }

    const channelSelect = screen.getByRole("combobox", { name: toolsChinese.channelFilter });
    fireEvent.click(channelSelect);
    fireEvent.click(await screen.findByRole("option", { name: /Work Feishu/ }));
    await waitFor(() => expect((router.state.location.search as { channel?: string }).channel).toBe("ch_online"));

    expect(await screen.findByRole("heading", { level: 2, name: toolsChinese.standardTools })).toBeTruthy();
    expect(screen.getByRole("heading", { level: 2, name: toolsChinese.channelExtensionTools })).toBeTruthy();
    expect(screen.getByText("message.send")).toBeTruthy();
    expect(screen.getByText("session.list")).toBeTruthy();
    expect(screen.getByText("feishu.doc_create")).toBeTruthy();
    expect(screen.queryByText("notify_ops")).toBeNull();
    expect(screen.queryByText("calendar.create_event")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /发送消息/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/tools/channel/ch_online/message.send"));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByText(toolsChinese.writableWarning)).toBeTruthy();

    await router.navigate({ to: "/ai/tools", search: { channel: "ch_online" } });
    fireEvent.click(await screen.findByRole("button", { name: toolsChinese.clearChannelFilter }));
    await waitFor(() => expect((router.state.location.search as { channel?: string }).channel).toBeUndefined());
    expect(await screen.findByText("notify_ops")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("M6: renders channel and plugin groups as flat non-collapsible cards regardless of group count", async () => {
  const channels = [1, 2, 3, 4].map((i) => ({ id: `ch_${i}`, type: "feishu", name: `Channel ${i}`, online: i % 2 === 1 }));
  const channelTools = [1, 2, 3, 4].map((i) => ({
    channelID: `ch_${i}`,
    name: `ch_${i}.action`,
    title: `Channel Action ${i}`,
    readOnly: true,
    online: i % 2 === 1,
  }));
  const plugins = [1, 2, 3, 4].map((i) => ({
    name: `pkg_${i}`,
    version: "1.0.0",
    description: `Plugin ${i}`,
    enabled: true,
    builtin: false,
    documents: [],
    tools: [{ name: `pkg_${i}.run`, description: `Run ${i}`, inputSchema: { type: "object" } }],
  }));

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/channels") return ok({ items: channels, pagination: {} });
    if (path === "/api/v1/channeltools") return ok({ items: channelTools, pagination: {} });
    if (path === "/api/v1/plugins") return ok({ items: plugins });
    return ok({ items: [], pagination: {} });
  });

  const { query } = mountToolsRouter("/ai/tools");
  try {
    fireEvent.click(await screen.findByRole("button", { name: new RegExp(`^${toolsChinese.channel}`) }));
    for (const i of [1, 2, 3, 4]) {
      expect(await screen.findByRole("heading", { level: 2, name: new RegExp(`Channel ${i}`) })).toBeTruthy();
      expect(screen.queryByRole("button", { name: new RegExp(`Channel ${i}`), expanded: false })).toBeNull();
      expect(screen.queryByRole("button", { name: new RegExp(`Channel ${i}`), expanded: true })).toBeNull();
    }
    expect(screen.getByText("ch_1.action")).toBeTruthy();

    fireEvent.click(getSourceTab(toolsChinese.plugin));
    for (const i of [1, 2, 3, 4]) {
      expect(await screen.findByRole("heading", { level: 2, name: new RegExp(`pkg_${i}`) })).toBeTruthy();
      expect(screen.queryByRole("button", { name: new RegExp(`pkg_${i}`), expanded: false })).toBeNull();
      expect(screen.queryByRole("button", { name: new RegExp(`pkg_${i}`), expanded: true })).toBeNull();
    }
    expect(screen.getByText("pkg_1.run")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("auto-expands builtin group during search and keeps non-builtin source groups flat non-collapsible", async () => {
  const builtinItems = [
    { id: "doc.list", name: "List docs", domain: "doc", description: "List documents", builtin: true, readOnly: true },
    { id: "notify_ops", name: "Notify ops", builtin: false, template: "httptool", description: "Ops alert", readOnly: false },
  ];
  const channels = [{ id: "ch_cal", type: "calendar", name: "Personal Calendar", online: false }];
  const channelTools = [
    { channelID: "ch_cal", name: "calendar.create_event", title: "Create Event", description: "Creates event", readOnly: false, online: false },
  ];
  const plugins = [
    {
      name: "crm",
      version: "1.0.0",
      description: "CRM",
      enabled: true,
      builtin: false,
      documents: [],
      tools: [{ name: "crm.score_lead", description: "Score lead", inputSchema: { type: "object" } }],
    },
  ];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") return ok({ items: builtinItems, pagination: {} });
    if (path === "/api/v1/channels") return ok({ items: channels, pagination: {} });
    if (path === "/api/v1/channeltools") return ok({ items: channelTools, pagination: {} });
    if (path === "/api/v1/plugins") return ok({ items: plugins });
    return ok({ items: [], pagination: {} });
  });

  const { query } = mountToolsRouter("/ai/tools");
  try {
    expect(await screen.findByText("calendar.create_event")).toBeTruthy();
    expect(screen.queryByText("doc.list")).toBeNull();
    expect(screen.queryByRole("button", { name: new RegExp(`^${toolsChinese.channelExtensionTools}`), expanded: true })).toBeNull();
    expect(screen.queryByRole("button", { name: new RegExp(`^${toolsChinese.customHttpTools}`), expanded: true })).toBeNull();
    expect(screen.queryByRole("button", { name: new RegExp(`^${toolsChinese.pluginTools}`), expanded: true })).toBeNull();
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.builtinTools}`), expanded: false })).toBeTruthy();

    const search = screen.getByRole("searchbox");
    fireEvent.change(search, { target: { value: "doc.list" } });
    expect(await screen.findByText("doc.list")).toBeTruthy();
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.builtinTools}`), expanded: true })).toBeTruthy();
    expect(screen.queryByText("notify_ops")).toBeNull();

    fireEvent.change(search, { target: { value: "no_such_tool_zzz" } });
    expect(await screen.findByText(toolsChinese.empty)).toBeTruthy();

    fireEvent.change(search, { target: { value: "" } });
    expect(await screen.findByText("notify_ops")).toBeTruthy();
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.builtinTools}`), expanded: false })).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("supports custom tool full-page create, detail playground, edit, and delete with zero form modals", async () => {
  let customTools: Array<{ id: string; name: string; description?: string; builtin: boolean; template: string; config?: Record<string, unknown>; readOnly?: boolean; inputSchema?: Record<string, unknown> }> = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tooltemplates") return ok({ items: [{ id: "httptool", name: "HTTP" }] });
    if (path === "/api/v1/tools") return ok({ items: customTools, pagination: {} });
    return ok({ items: [], pagination: {} });
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string, options?: unknown) => {
    if (path === "/api/v1/call") {
      return ok({ output: JSON.stringify({ dispatched: true }) }, { "X-Call-ID": "call_custom_1" });
    }
    const body = (options as { body: { id: string; template: string; name?: string; description: string; config: Record<string, unknown> } }).body;
    customTools = [{
      id: body.id,
      name: body.name || body.id,
      description: body.description,
      builtin: false,
      template: body.template,
      config: body.config,
      readOnly: false,
      inputSchema: { type: "object", properties: { msg: { type: "string" } } },
    }];
    return ok({});
  });
  const put = vi.spyOn(client, "PUT").mockImplementation(async (_path: string, options?: unknown) => {
    const body = (options as { body: { name: string; description: string; config: Record<string, unknown> } }).body;
    customTools = customTools.map((t) => ({ ...t, name: body.name, description: body.description, config: body.config }));
    return ok({});
  });
  const del = vi.spyOn(client, "DELETE").mockImplementation(async () => {
    customTools = [];
    return ok({});
  });

  const { query, router } = mountToolsRouter("/ai/tools");
  try {
    expect(await screen.findByText(toolsChinese.empty)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: toolsChinese.create }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/tools/new"));
    expect(screen.queryByRole("dialog")).toBeNull();

    await screen.findByRole("option", { name: "HTTP（httptool）" });
    fireEvent.change(screen.getByRole("combobox", { name: new RegExp(`^${toolsChinese.toolType}`) }), { target: { value: "httptool" } });
    const config = { url: "https://example.invalid/hook", method: "POST", inputSchema: { type: "object" }, readOnly: false };
    fireEvent.change(screen.getByLabelText(/配置（JSON）/), { target: { value: JSON.stringify(config) } });
    const id = screen.getByRole("textbox", { name: /^ID/ });
    fireEvent.change(id, { target: { value: "my-tool" } });
    fireEvent.click(screen.getByRole("button", { name: toolsChinese.createButton }));
    expect((await screen.findByRole("alert")).textContent).toBe("ID 需小写字母开头，仅含小写字母、数字或下划线，最长 64 字节");
    expect(post).not.toHaveBeenCalled();

    fireEvent.change(id, { target: { value: "my_tool" } });
    fireEvent.click(screen.getByRole("button", { name: toolsChinese.createButton }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/tools", { body: { id: "my_tool", template: "httptool", name: undefined, description: "", config } }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/tools/custom/my_tool"));

    expect(await screen.findByText(toolsChinese.writableWarning)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/call", { body: { name: "my_tool", args: {} } }));
    expect(await screen.findByText(toolsChinese.runSucceeded)).toBeTruthy();
    expect(screen.getByText(/dispatched/)).toBeTruthy();
    expect(screen.getByText("call_custom_1")).toBeTruthy();

    await router.navigate({ to: "/ai/tools/custom/$toolID/edit", params: { toolID: "my_tool" } });
    fireEvent.change(await screen.findByLabelText(/^名称/), { target: { value: "Updated Ops" } });
    fireEvent.click(screen.getByRole("button", { name: toolsChinese.save }));
    await waitFor(() => expect(put).toHaveBeenCalled());
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/tools/custom/my_tool"));
    expect(await screen.findByRole("heading", { level: 2, name: "Updated Ops" })).toBeTruthy();

    await router.navigate({ to: "/ai/tools/custom/$toolID/edit", params: { toolID: "my_tool" } });
    fireEvent.click(await screen.findByRole("button", { name: toolsChinese.deleteToolAction }));
    const confirmDialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirmDialog).getByRole("button", { name: toolsChinese.deleteAction }));
    await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/tools/{id}", { params: { path: { id: "my_tool" } } }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/tools"));
  } finally {
    query.clear();
  }
});

it("executes channel tools via POST /api/v1/channels/{channelID}/call, syncs Form/JSON, and blocks offline, sync.pull, or read-only non-admin writes", async () => {
  const chOnline = { id: "ch_tg", type: "telegram", name: "Telegram Support", online: true };
  const chOffline = { id: "ch_off", type: "wechat", name: "Offline WeChat", online: false };
  vi.spyOn(client, "GET").mockImplementation(async (path: string, opts?: { params?: { path?: { channelID?: string } } }) => {
    const chID = opts?.params?.path?.channelID;
    if (path === "/api/v1/channels/{channelID}") return ok(chID === "ch_off" ? chOffline : chOnline);
    if (path === "/api/v1/channels/{channelID}/tools") {
      if (chID === "ch_off") {
        return ok({
          online: false,
          items: [{ name: "message.list", title: "读取消息列表", readOnly: true, inputSchema: { type: "object", properties: { sessionID: { type: "string" } } } }],
        });
      }
      return ok({
        online: true,
        items: [
          { name: "message.send", title: "发送消息", description: "Send a message", readOnly: false, inputSchema: { type: "object", properties: { sessionID: { type: "string" } }, required: ["sessionID"] } },
          { name: "sync.pull", title: "同步拉取", readOnly: true, stream: true },
        ],
      });
    }
    return ok({ items: [], pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({ messageID: "m_1" }, { "X-Call-ID": "call_ch_42" }));

  const first = mountToolsRouter("/ai/tools/channel/ch_tg/message.send", { kind: "apikey", admin: true, channelPermissions: [] });
  try {
    expect(await screen.findByText(toolsChinese.writableWarning)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: toolsChinese.jsonTab }));
    const jsonArea = screen.getByRole("textbox", { name: automationsText.functionInputJsonObject });
    fireEvent.change(jsonArea, { target: { value: JSON.stringify({ sessionID: "sess_9" }) } });
    fireEvent.click(screen.getByRole("button", { name: toolsChinese.formTab }));
    expect(await screen.findByDisplayValue("sess_9")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/channels/{channelID}/call", {
        params: { path: { channelID: "ch_tg" } },
        body: { name: "message.send", arguments: { sessionID: "sess_9" }, stream: false },
      });
    });
    expect(await screen.findByText("call_ch_42")).toBeTruthy();
    expect(screen.getByText(/m_1/)).toBeTruthy();
  } finally {
    first.query.clear();
    cleanup();
  }

  const second = mountToolsRouter("/ai/tools/channel/ch_off/message.list", { kind: "apikey", admin: true, channelPermissions: [] });
  try {
    expect(await screen.findByText(toolsChinese.offlineRunNotice)).toBeTruthy();
    expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(true);
  } finally {
    second.query.clear();
    cleanup();
  }

  const third = mountToolsRouter("/ai/tools/channel/ch_tg/sync.pull", { kind: "apikey", admin: true, channelPermissions: [] });
  try {
    expect(await screen.findByRole("button", { name: channelsText.streamingCallsOnly })).toBeTruthy();
    expect((screen.getByRole("button", { name: channelsText.streamingCallsOnly }) as HTMLButtonElement).disabled).toBe(true);
  } finally {
    third.query.clear();
    cleanup();
  }

  const fourth = mountToolsRouter("/ai/tools/channel/ch_tg/message.send", {
    kind: "apikey",
    admin: false,
    allChannels: false,
    channelPermissions: [{ channelID: "ch_tg", readOnly: true }],
  });
  try {
    expect(await screen.findByText(channelsText.writeToolRequiresWritePermission)).toBeTruthy();
    expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(true);
  } finally {
    fourth.query.clear();
  }
});

it("executes plugin and MCP tools via POST /api/v1/call on their dedicated detail pages", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/plugins") {
      return ok({
        items: [{
          name: "daily-chat-analyst",
          version: "0.2.0",
          enabled: true,
          tools: [{ name: "analyze-range", description: "Analyze chat range", readOnly: true, inputSchema: { type: "object", properties: { days: { type: "integer" } } } }],
        }],
      });
    }
    if (path === "/api/v1/mcp-servers/{id}") {
      return ok({
        id: "mcp_kb",
        name: "Knowledge Base",
        slug: "kb",
        mode: "on_demand",
        tools: [{ name: "kb_search", title: "Search KB", description: "Search docs", readOnlyHint: true, inputSchema: { type: "object", properties: { q: { type: "string" } } } }],
      });
    }
    return ok({ items: [], pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({ output: JSON.stringify({ hits: 3 }) }));

  const pluginView = mountToolsRouter("/ai/tools/plugin/daily-chat-analyst/analyze-range");
  try {
    expect(await screen.findByRole("heading", { level: 2, name: "analyze-range" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/call", {
        body: { name: "daily-chat-analyst.analyze-range", args: {} },
      });
    });
    expect(await screen.findByText(/hits/)).toBeTruthy();
  } finally {
    pluginView.query.clear();
    cleanup();
  }

  postSpy.mockClear();
  const mcpView = mountToolsRouter("/ai/tools/mcp/mcp_kb/kb_search");
  try {
    expect(await screen.findByRole("heading", { level: 2, name: "Search KB" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/call", {
        body: { name: "mcp.kb.kb_search", args: {} },
      });
    });
  } finally {
    mcpView.query.clear();
  }
});

it("reads every page of tools, hides chatDirect meta tools, and switches cleanly between tabs", async () => {
  const items = Array.from({ length: 101 }, (_, i) => ({
    id: `fixture_${i}`,
    name: `Read fixture ${i}`,
    builtin: true,
    chatDirect: i === 100,
    domain: i === 0 ? "doc" : "table",
    readOnly: true,
  }));
  const configured = { id: "notify_ops", name: "Notify ops", builtin: false, template: "httptool" };
  const get = vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path === "/api/v1/tools") {
      const after = (options as { params?: { query?: { after?: string } } } | undefined)?.params?.query?.after;
      return after ? ok({ items: [...items.slice(100), configured], pagination: {} }) : ok({ items: items.slice(0, 100), pagination: { has_more_after: true, after_cursor: "next" } });
    }
    return ok({ items: [], pagination: {} });
  });
  const { query } = mountToolsRouter("/ai/tools");
  try {
    expect(await screen.findByText("notify_ops")).toBeTruthy();
    expect(get).toHaveBeenCalledWith("/api/v1/tools", { params: { query: { after: "next", limit: 100 } } });
    expect(get).not.toHaveBeenCalledWith("/api/v1/chat/config", expect.anything());
    expect(screen.queryByText("fixture_100")).toBeNull();

    fireEvent.click(getSourceTab(toolsChinese.builtin));
    expect(screen.getByText("fixture_0")).toBeTruthy();
    expect(screen.getByRole("heading", { level: 2, name: "文档" })).toBeTruthy();
    expect(screen.queryByText("notify_ops")).toBeNull();
    expect(screen.queryByText("fixture_100")).toBeNull();

    fireEvent.click(getSourceTab(toolsChinese.customHttp));
    expect(screen.getByText("notify_ops")).toBeTruthy();
    expect(screen.queryByText("fixture_0")).toBeNull();
  } finally { query.clear(); }
});

it("TestS12ToolsReadStatesWeb", async () => {
  let mode = "pending";
  let releaseTools: ((result: never) => void) | undefined;
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/tools" && mode === "pending") return new Promise((resolve) => { releaseTools = resolve; }) as never;
    if (path === "/api/v1/tools" && mode === "forbidden") return { error: { code: "common.permission_denied", message: "Tool list forbidden." }, response: new Response(null, { status: 403 }) } as never;
    if (path === "/api/v1/tools") return ok({ items: [{ id: "doc.read", name: "Read document", domain: "doc", builtin: true, managementOnly: false }], pagination: { has_more_before: false, has_more_after: false } });
    return ok({ items: [], pagination: {} });
  });
  const { query } = mountToolsRouter("/ai/tools");
  try {
    await waitFor(() => expect(releaseTools).toBeDefined());
    expect(screen.queryByText("暂无工具")).toBeNull();
    mode = "forbidden";
    await act(async () => releaseTools?.({ error: { code: "common.permission_denied", message: "Tool list forbidden." }, response: new Response(null, { status: 403 }) } as never));
    fireEvent.click(await screen.findByText("详情"));
    expect(await screen.findByText("Tool list forbidden.")).toBeTruthy();
    mode = "ready";
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    const builtinToggle = await screen.findByRole("button", { name: new RegExp(`^${toolsChinese.builtin}`), expanded: false });
    fireEvent.click(builtinToggle);
    expect(await screen.findByText("Read document")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("filters out agentVisible:false plugin tools and navigates to plugin detail tools tab from source badge", async () => {
  const plugins = [
    {
      name: "daily-chat-analyst",
      title: "每日聊天洞察",
      version: "0.2.0",
      description: "Chat analyst",
      enabled: true,
      builtin: false,
      documents: [],
      tools: [
        { name: "analyze-range", description: "分析日期范围内的聊天", readOnly: true, agentVisible: true, inputSchema: { type: "object" } },
        { name: "push-digest", description: "推送摘要", readOnly: false, agentVisible: true, inputSchema: { type: "object" } },
        { name: "internal-sync", description: "仅自动化调用的后台工具", readOnly: false, agentVisible: false, inputSchema: { type: "object" } },
      ],
    },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/plugins") return ok({ items: plugins });
    return ok({ items: [], pagination: {} });
  });

  const { query, router } = mountToolsRouter("/ai/tools");
  try {
    expect(await screen.findByText("analyze-range")).toBeTruthy();
    expect(screen.getByText("push-digest")).toBeTruthy();
    expect(screen.queryByText("internal-sync")).toBeNull();

    const analyzeRow = screen.getByText("analyze-range").closest<HTMLElement>("[data-tool-row]")!;
    expect(within(analyzeRow).getByText(toolsChinese.readOnly)).toBeTruthy();
    const pushRow = screen.getByText("push-digest").closest<HTMLElement>("[data-tool-row]")!;
    expect(within(pushRow).getByText(toolsChinese.writable)).toBeTruthy();

    const sourceBadge = within(analyzeRow).getByRole("button", { name: /daily-chat-analyst/ });
    fireEvent.click(sourceBadge);
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/installed/daily-chat-analyst");
      expect((router.state.location.search as { tab?: string }).tab).toBe("tools");
    });
  } finally {
    query.clear();
  }
});

it("M1: live channel.status events immediately sync offline state in ToolsPanel and ChannelToolDetailPage and disable execution", async () => {
  const listeners = new Set<(event: CloudEvent) => void>();
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => listeners.delete(fn);
  });
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});

  let online = true;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_live", type: "telegram", name: "Live Telegram", online }], pagination: {} });
    }
    if (path === "/api/v1/channels/{channelID}") {
      return ok({ id: "ch_live", type: "telegram", name: "Live Telegram", online });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({
        online,
        items: [{ name: "message.list", title: "读取消息列表", readOnly: true }],
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const listView = mountToolsRouter("/ai/tools?channel=ch_live", {
    kind: "apikey",
    admin: true,
    channelPermissions: [],
  });
  try {
    expect(await screen.findByText("message.list")).toBeTruthy();
    expect(screen.queryByText(channelsText.offlineSnapshotHint)).toBeNull();

    online = false;
    await act(async () => {
      for (const fn of listeners) {
        fn({ type: "channel.status", source: "/channels/ch_live", data: { online: false } } as CloudEvent);
      }
    });
    expect(await screen.findByText(channelsText.offlineSnapshotHint)).toBeTruthy();
  } finally {
    listView.query.clear();
    cleanup();
  }

  online = true;
  const detailView = mountToolsRouter("/ai/tools/channel/ch_live/message.list", {
    kind: "apikey",
    admin: true,
    channelPermissions: [],
  });
  try {
    const runBtn = (await screen.findByRole("button", { name: channelsText.run })) as HTMLButtonElement;
    expect(runBtn.disabled).toBe(false);

    online = false;
    await act(async () => {
      for (const fn of listeners) {
        fn({ type: "channel.status", source: "/channels/ch_live", data: { online: false } } as CloudEvent);
      }
    });
    expect(await screen.findByText(toolsChinese.offlineRunNotice)).toBeTruthy();
    expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(true);
  } finally {
    detailView.query.clear();
  }
});

it("M2: clears stale Form draft invalidFields when switching to JSON mode and typing valid JSON", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") {
      return ok({
        items: [{
          id: "doc.search",
          name: "Search docs",
          domain: "doc",
          builtin: true,
          readOnly: true,
          inputSchema: {
            type: "object",
            properties: { limit: { type: "integer" } },
            required: ["limit"],
          },
        }],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({ output: JSON.stringify({ ok: true }) }));

  const { query } = mountToolsRouter("/ai/tools/builtin/doc.search");
  try {
    const limitInput = await screen.findByRole("textbox", { name: /limit/i });
    fireEvent.change(limitInput, { target: { value: "5" } });
    fireEvent.change(limitInput, { target: { value: "" } });
    const runBtn = screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement;
    expect(runBtn.disabled).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: toolsChinese.formTab }));
    expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
    expect(postSpy).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: toolsChinese.jsonTab }));
    const jsonArea = screen.getByRole("textbox", { name: automationsText.functionInputJsonObject });
    fireEvent.change(jsonArea, { target: { value: JSON.stringify({ limit: 10 }) } });
    await waitFor(() => expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(false));

    fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
    await waitFor(() => expect(postSpy).toHaveBeenCalledWith("/api/v1/call", { body: { name: "doc.search", args: { limit: 10 } } }));
  } finally {
    query.clear();
  }
});

it("M3: allows JSON arguments for open object inputSchema { type: object } and preserves raw schema", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") {
      return ok({
        items: [{
          id: "open_tool",
          name: "Open Object Tool",
          builtin: false,
          template: "httptool",
          readOnly: true,
          inputSchema: { type: "object" },
        }],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({ output: JSON.stringify({ echoed: true }) }));

  const { query } = mountToolsRouter("/ai/tools/custom/open_tool");
  try {
    const jsonArea = await screen.findByRole("textbox", { name: automationsText.functionInputJsonObject });
    expect(screen.queryByText(channelsText.noParametersRequired)).toBeNull();
    fireEvent.change(jsonArea, { target: { value: JSON.stringify({ dynamicKey: "hello" }) } });
    fireEvent.click(screen.getByRole("button", { name: channelsText.run }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/call", {
        body: { name: "open_tool", args: { dynamicKey: "hello" } },
      });
    });

    fireEvent.click(screen.getByText(toolsChinese.inputSchema));
    expect(screen.getByText(/"type": "object"/)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("M5: preserves X-Call-ID and partial failure output when /api/v1/call or channel call fails", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") {
      return ok({
        items: [{ id: "doc.read", name: "Read document", domain: "doc", builtin: true, readOnly: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/channels/{channelID}") {
      return ok({ id: "ch_err", type: "feishu", name: "Work Feishu", online: true });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({ online: true, items: [{ name: "feishu.fetch", readOnly: true }] });
    }
    return ok({ items: [], pagination: {} });
  });
  vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/call") {
      return {
        error: {
          code: "common.upstream_error",
          message: "Partial failure from upstream",
          data: { output: JSON.stringify({ partialRows: 2 }) },
        },
        response: new Response(null, { status: 502, headers: { "X-Call-ID": "call_fail_1" } }),
      } as never;
    }
    return {
      error: {
        code: "channel.failed",
        message: "Channel error occurred",
        data: { errorCode: "RATE_LIMIT", retryAfter: 30 },
      },
      response: new Response(null, { status: 502, headers: { "X-Call-ID": "call_ch_fail_2" } }),
    } as never;
  });

  const builtinView = mountToolsRouter("/ai/tools/builtin/doc.read");
  try {
    fireEvent.click(await screen.findByRole("button", { name: channelsText.run }));
    expect(await screen.findByText(toolsChinese.runFailed)).toBeTruthy();
    expect(screen.getByText("call_fail_1")).toBeTruthy();
    expect(screen.getByText("Partial failure from upstream")).toBeTruthy();
    expect(screen.getByText(/partialRows/)).toBeTruthy();
  } finally {
    builtinView.query.clear();
    cleanup();
  }

  const chView = mountToolsRouter("/ai/tools/channel/ch_err/feishu.fetch", {
    kind: "apikey",
    admin: true,
    channelPermissions: [],
  });
  try {
    fireEvent.click(await screen.findByRole("button", { name: channelsText.run }));
    expect(await screen.findByText(toolsChinese.runFailed)).toBeTruthy();
    expect(screen.getByText("call_ch_fail_2")).toBeTruthy();
    expect(screen.getByText("Channel error occurred")).toBeTruthy();
    expect(screen.getByText(/RATE_LIMIT/)).toBeTruthy();
  } finally {
    chView.query.clear();
  }
});

it("M6: renders empty output honestly without showing fake {} when response output is empty", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") {
      return ok({
        items: [{ id: "doc.ping", name: "Ping doc", domain: "doc", builtin: true, readOnly: true }],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });
  vi.spyOn(client, "POST").mockResolvedValue(ok({ output: "" }));

  const { query, container } = mountToolsRouter("/ai/tools/builtin/doc.ping");
  try {
    fireEvent.click(await screen.findByRole("button", { name: channelsText.run }));
    expect(await screen.findByText(toolsChinese.runSucceeded)).toBeTruthy();
    const resultBlock = container.querySelector<HTMLElement>("[data-tool-run-result]")!;
    const resultSection = resultBlock.closest("section")!;
    expect(within(resultBlock).queryByText("{}")).toBeNull();
    expect(within(resultBlock).getByText(toolsChinese.emptyOutput)).toBeTruthy();
    expect(within(resultSection).queryByRole("button", { name: channelsText.copy })).toBeNull();
  } finally {
    query.clear();
  }
});

it("supports custom tool keyboard row menu (Shift+F10) and builtin title fallback with copyable Tool ID", async () => {
  const customTool = { id: "notify_ops", name: "Notify ops", builtin: false, template: "httptool", readOnly: false };
  const builtinTool = { id: "opaque_fixture", name: "Source fallback", domain: "system", builtin: true, readOnly: true };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") return ok({ items: [customTool, builtinTool], pagination: {} });
    return ok({ items: [], pagination: {} });
  });
  const del = vi.spyOn(client, "DELETE").mockResolvedValue(ok({}));
  const writeText = vi.fn().mockResolvedValue(undefined);
  const previousClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

  const { query, router } = mountToolsRouter("/ai/tools");
  try {
    const row = (await screen.findByText("Notify ops")).closest<HTMLElement>("[data-tool-row]")!;
    fireEvent.keyDown(row, { key: "F10", shiftKey: true });
    const menu = within(await screen.findByRole("menu"));
    fireEvent.click(menu.getByRole("menuitem", { name: "删除 notify_ops" }));
    const confirmDialog = within(await screen.findByRole("alertdialog"));
    fireEvent.click(confirmDialog.getByRole("button", { name: toolsChinese.deleteAction }));
    await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/tools/{id}", { params: { path: { id: "notify_ops" } } }));

    await router.navigate({ to: "/ai/tools/builtin/$toolID", params: { toolID: "opaque_fixture" } });
    expect(await screen.findByRole("heading", { level: 2, name: "Source fallback" })).toBeTruthy();
    fireEvent.click(screen.getByText("技术信息"));
    fireEvent.click(screen.getByRole("button", { name: "复制工具 ID" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("opaque_fixture"));
  } finally {
    query.clear();
    if (previousClipboard) Object.defineProperty(navigator, "clipboard", previousClipboard);
    else Reflect.deleteProperty(navigator, "clipboard");
  }
});

it("Pack C: Tool Playground removes FunctionInput chrome, avoids premature red errors, renders normal optional inputs, and shows labeled topbar button", async () => {
  const chOnline = { id: "ch_tg", type: "telegram", name: "Telegram · 海外客户支持值班", online: true };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels/{channelID}") return ok(chOnline);
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({
        online: true,
        items: [{
          name: "message.send",
          description: "向一个会话发送文字",
          readOnly: false,
          inputSchema: {
            type: "object",
            required: ["sessionID"],
            properties: {
              sessionID: { type: "string", description: "目标会话 ID" },
              limit: { type: "integer", description: "数量" },
              anchorMessageID: { type: "string", description: "引用消息 ID" },
            },
          },
        }],
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const { query } = mountToolsRouter("/ai/tools/channel/ch_tg/message.send", {
    kind: "apikey",
    admin: true,
    channelPermissions: [],
  });
  try {
    expect(await screen.findByRole("heading", { level: 2, name: "发送消息" })).toBeTruthy();
    const viewChannelLink = screen.getByRole("link", { name: toolsChinese.viewChannel });
    expect(viewChannelLink.textContent).toContain(toolsChinese.viewChannel);

    expect(screen.queryByRole("button", { name: automationsText.advancedJson })).toBeNull();
    expect(screen.queryByText(automationsText.functionInput)).toBeNull();
    expect(screen.queryByRole("button", { name: new RegExp(`^${automationsText.settings}`) })).toBeNull();

    expect(screen.queryByText(automationsText.thisFieldIsRequired)).toBeNull();
    const sessionInput = screen.getByLabelText(/sessionID/i);
    expect(sessionInput.getAttribute("aria-invalid")).not.toBe("true");

    const limitInput = screen.getByLabelText(/limit/i);
    expect(limitInput.getAttribute("inputmode")).toBeTruthy();
    fireEvent.change(limitInput, { target: { value: "not-a-number" } });
    expect(await screen.findByText(automationsText.enterAnInteger)).toBeTruthy();
    expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.change(limitInput, { target: { value: "" } });
    expect(screen.queryByText(automationsText.enterAnInteger)).toBeNull();

    fireEvent.blur(sessionInput);
    expect(await screen.findByText(automationsText.thisFieldIsRequired)).toBeTruthy();
    expect(sessionInput.getAttribute("aria-invalid")).toBe("true");

    fireEvent.change(sessionInput, { target: { value: "-1002148830517" } });
    expect(screen.queryByText(automationsText.thisFieldIsRequired)).toBeNull();
    expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(false);
  } finally {
    query.clear();
  }
});

it("M3: initializes required boolean fields to match visible Switch state so Run works immediately", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") {
      return ok({
        items: [{
          id: "local_agent.set",
          name: "Toggle local agent",
          domain: "local_agent",
          builtin: true,
          readOnly: false,
          inputSchema: {
            type: "object",
            required: ["enabled"],
            properties: {
              enabled: { type: "boolean", description: "启用或停用本地 Agent" },
            },
          },
        }],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({ output: JSON.stringify({ enabled: false }) }));

  const { query } = mountToolsRouter("/ai/tools/builtin/local_agent.set");
  try {
    const enabledSwitch = await screen.findByRole("switch", { name: "enabled" });
    expect(enabledSwitch.getAttribute("data-state")).toBe("unchecked");
    const runBtn = screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement;
    expect(runBtn.disabled).toBe(false);

    fireEvent.click(runBtn);
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/call", {
        body: { name: "local_agent.set", args: { enabled: false } },
      });
    });
  } finally {
    query.clear();
  }
});

it("M4: surfaces nested array/object validation errors visibly below the property textarea", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tools") {
      return ok({
        items: [{
          id: "file.resolve",
          name: "Resolve files",
          domain: "file",
          builtin: true,
          readOnly: true,
          inputSchema: {
            type: "object",
            required: ["refs"],
            properties: {
              refs: { type: "array", items: { type: "string" }, description: "文件引用列表" },
            },
          },
        }],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const { query } = mountToolsRouter("/ai/tools/builtin/file.resolve");
  try {
    const refsArea = await screen.findByLabelText(/refs/i);
    fireEvent.change(refsArea, { target: { value: "[123]" } });

    expect(await screen.findByText(new RegExp(automationsText.enterText))).toBeTruthy();
    expect(refsArea.getAttribute("aria-invalid")).toBe("true");
    expect((screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement).disabled).toBe(true);
  } finally {
    query.clear();
  }
});

it("M5 & M6: renders writable badge for MCP readOnlyHint=false tools and renders MCP groups as flat non-collapsible cards", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/mcp-servers") {
      return ok({
        items: [{ id: "mcp_kb", name: "Knowledge Base", slug: "kb", mode: "on_demand" }],
      });
    }
    if (path === "/api/v1/mcp-servers/{id}") {
      return ok({
        id: "mcp_kb",
        name: "Knowledge Base",
        slug: "kb",
        mode: "on_demand",
        tools: [
          { name: "kb_read", title: "Read KB", readOnlyHint: true, effectiveMode: "enabled" },
          { name: "kb_write", title: "Write KB", readOnlyHint: false, effectiveMode: "on_demand" },
        ],
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const { query } = mountToolsRouter("/ai/tools");
  try {
    expect(await screen.findByText("mcp.kb.kb_write")).toBeTruthy();
    const readRow = screen.getByText("mcp.kb.kb_read").closest<HTMLElement>("[data-tool-row]")!;
    const writeRow = screen.getByText("mcp.kb.kb_write").closest<HTMLElement>("[data-tool-row]")!;
    expect(within(readRow).getByText(toolsChinese.readOnly)).toBeTruthy();
    expect(within(writeRow).getByText(toolsChinese.writable)).toBeTruthy();
    expect(screen.queryByRole("button", { name: new RegExp(`^${toolsChinese.mcpTools}`), expanded: true })).toBeNull();

    fireEvent.click(getSourceTab(toolsChinese.mcp));
    expect(await screen.findByRole("heading", { level: 2, name: /Knowledge Base/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Knowledge Base/, expanded: true })).toBeNull();
    expect(screen.queryByRole("button", { name: /Knowledge Base/, expanded: false })).toBeNull();
  } finally {
    query.clear();
  }
});

it("C8: shows call-log recording hint only for channel tools and concise run-once hint for non-channel tools", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return ok({ id: "ch_tg", type: "telegram", name: "Telegram Support", online: true });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({ online: true, items: [{ name: "message.list", readOnly: true }] });
    }
    if (path === "/api/v1/tools") {
      return ok({
        items: [{ id: "doc.read", name: "Read doc", domain: "doc", builtin: true, readOnly: true }],
        pagination: {},
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const channelView = mountToolsRouter("/ai/tools/channel/ch_tg/message.list", {
    kind: "apikey",
    admin: true,
    channelPermissions: [],
  });
  try {
    expect(await screen.findByText(toolsChinese.runRecordedHint)).toBeTruthy();
    expect(screen.queryByText("只执行一次并返回实时结果，不自动重试。")).toBeNull();
  } finally {
    channelView.query.clear();
    cleanup();
  }

  const builtinView = mountToolsRouter("/ai/tools/builtin/doc.read");
  try {
    expect(await screen.findByText("只执行一次并返回实时结果，不自动重试。")).toBeTruthy();
    expect(screen.queryByText(toolsChinese.runRecordedHint)).toBeNull();
  } finally {
    builtinView.query.clear();
  }
});
