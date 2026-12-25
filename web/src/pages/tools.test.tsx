// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { toolsChinese, toolsEnglish } from "@/locales/tools";
import ToolsPage from "./tools";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({ matches: query.includes("reduce"), media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => { cleanup(); vi.restoreAllMocks(); });
const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

const ALL_23_DOMAINS = [
  "doc", "table", "inbox", "channel", "local_agent", "message", "identity", "directory",
  "outbox", "file", "plugin", "automation", "run", "analyze", "model", "skill",
  "httptool", "storage", "apikey", "remote", "webhook", "system", "chat",
];

const getSourceTab = (label: string, groupLabel = toolsChinese.sourceFilter) =>
  within(screen.getByRole("group", { name: groupLabel })).getByRole("button", { name: new RegExp(`^${label}`) });

it("renders concise English copy, keeps built-in collapsed on All, and maps all 23 domains as non-collapsible headings on Built-in tab", async () => {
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
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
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

    fireEvent.click(screen.getByText("doc.list"));
    const builtinDetail = within(await screen.findByRole("dialog"));
    expect(builtinDetail.getByText(toolsEnglish.readOnly).className).not.toContain("success");
    fireEvent.click(builtinDetail.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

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
  } finally { query.clear(); }
});

it("keeps toolbar fixed without channel dropdown, groups by source/channel/plugin, and omits redundant plugin badge", async () => {
  const builtinItems = [
    { id: "search", name: "Search tools", domain: "discovery", builtin: true, chatDirect: true, readOnly: true },
    { id: "call", name: "Call tool", domain: "discovery", builtin: true, chatDirect: true, readOnly: false },
    { id: "execute", name: "Execute script", domain: "discovery", builtin: true, chatDirect: true, readOnly: false },
    { id: "ask_user", name: "Ask user", domain: "assistant", builtin: true, chatDirect: true, readOnly: true },
    { id: "doc.list", name: "List docs", domain: "doc", description: "List documents", builtin: true, chatDirect: false, readOnly: true },
    { id: "table.list", name: "List tables", domain: "table", description: "List tables", builtin: true, chatDirect: false, readOnly: true },
    { id: "notify_ops", name: "Notify ops", builtin: false, template: "httptool", description: "Webhook call", readOnly: false },
  ];
  const channels = [
    { id: "ch_online", type: "feishu", name: "Work Feishu", online: true },
    { id: "ch_offline", type: "calendar", name: "Personal Calendar", online: false },
  ];
  const channelTools = [
    { channelID: "ch_online", name: "feishu.doc_create", title: "Create Feishu Doc", description: "Creates a doc", readOnly: true, online: true },
    { channelID: "ch_offline", name: "calendar.create_event", title: "Create Event", description: "Creates a calendar event", readOnly: false, online: false },
  ];
  const plugins = [
    {
      name: "crm",
      version: "1.0.0",
      description: "CRM tools",
      enabled: true,
      builtin: false,
      documents: [],
      tools: [
        { name: "crm.score_lead", description: "Score a sales lead", inputSchema: { type: "object" } },
      ],
    },
    {
      name: "disabled_pkg",
      version: "1.0.0",
      description: "Disabled package",
      enabled: false,
      builtin: false,
      documents: [],
      tools: [
        { name: "disabled_pkg.hidden", description: "Should stay hidden", inputSchema: { type: "object" } },
      ],
    },
  ];

  const channelToolQueries: unknown[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    if (path === "/api/v1/tooltemplates") return ok({ items: [] });
    if (path === "/api/v1/tools") return ok({ items: builtinItems, pagination: {} });
    if (path === "/api/v1/channels") return ok({ items: channels, pagination: {} });
    if (path === "/api/v1/plugins") return ok({ items: plugins });
    if (path === "/api/v1/channeltools") {
      channelToolQueries.push(options);
      return ok({ items: channelTools, pagination: {} });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
  try {
    expect(await screen.findByText("notify_ops")).toBeTruthy();
    expect(await screen.findByText("feishu.doc_create")).toBeTruthy();
    expect(screen.getByText("calendar.create_event")).toBeTruthy();
    expect(await screen.findByText("crm.score_lead")).toBeTruthy();
    expect(screen.queryByText("doc.list")).toBeNull();
    expect(screen.queryByText("disabled_pkg.hidden")).toBeNull();
    for (const metaID of ["search", "call", "execute", "ask_user"]) {
      expect(screen.queryByText(metaID)).toBeNull();
    }
    expect(screen.queryByRole("combobox")).toBeNull();

    const headings = screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent ?? "");
    expect(headings.map((h) => h.replace(/\d+$/, "").trim())).toEqual([
      toolsChinese.customHttp,
      toolsChinese.channel,
      toolsChinese.plugin,
      toolsChinese.builtin,
    ]);
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.builtin}`), expanded: false })).toBeTruthy();

    const onlineRow = screen.getByRole("row", { name: /feishu\.doc_create/ });
    expect(within(onlineRow).getByText("Work Feishu")).toBeTruthy();
    expect(within(onlineRow).queryByText("在线")).toBeNull();
    expect(within(onlineRow).queryByText(toolsChinese.offlineSnapshot)).toBeNull();
    const onlineReadOnlyBadge = within(onlineRow).getByText(toolsChinese.readOnly);
    expect(onlineReadOnlyBadge.className).not.toContain("success");

    const offlineRow = screen.getByRole("row", { name: /calendar\.create_event/ });
    expect(within(offlineRow).getByText("Personal Calendar")).toBeTruthy();
    expect(within(offlineRow).getByText(toolsChinese.offlineSnapshot)).toBeTruthy();

    fireEvent.click(within(onlineRow).getByRole("button", { name: /Create Feishu Doc/ }));
    const channelDetail = within(await screen.findByRole("dialog"));
    expect(channelDetail.queryByText("在线")).toBeNull();
    expect(channelDetail.queryByText(toolsChinese.offlineSnapshot)).toBeNull();
    expect(channelDetail.getByText(toolsChinese.readOnly).className).not.toContain("success");
    fireEvent.click(channelDetail.getByRole("button", { name: "关闭" }));

    fireEvent.click(getSourceTab(toolsChinese.channel));
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(await screen.findByText("feishu.doc_create")).toBeTruthy();
    expect(screen.getByText("calendar.create_event")).toBeTruthy();

    const onlineHeader = screen.getByRole("button", { name: /Work Feishu/, expanded: true });
    expect(within(onlineHeader).queryByText("在线")).toBeNull();
    expect(within(onlineHeader).queryByText(toolsChinese.offlineSnapshot)).toBeNull();
    const offlineHeader = screen.getByRole("button", { name: /Personal Calendar/, expanded: true });
    expect(within(offlineHeader).getByText(toolsChinese.offlineSnapshot)).toBeTruthy();

    fireEvent.click(offlineHeader);
    expect(screen.getByRole("button", { name: /Personal Calendar/, expanded: false })).toBeTruthy();
    expect(screen.queryByText("calendar.create_event")).toBeNull();
    expect(screen.getByText("feishu.doc_create")).toBeTruthy();

    expect(channelToolQueries).toHaveLength(1);
    expect(channelToolQueries[0]).toEqual({
      params: { query: { channelID: undefined, excludeStandard: true, after: undefined, limit: 500 } },
    });

    fireEvent.click(getSourceTab(toolsChinese.plugin));
    expect(screen.queryByRole("combobox")).toBeNull();
    const pluginHeader = await screen.findByRole("button", { name: /crm/, expanded: true });
    expect(pluginHeader).toBeTruthy();
    const pluginTable = screen.getByRole("table");
    expect(within(pluginTable).getByText("crm.score_lead")).toBeTruthy();
    expect(within(pluginTable).queryByText(toolsChinese.plugin)).toBeNull();

    fireEvent.click(getSourceTab(toolsChinese.customHttp));
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.getByText("notify_ops")).toBeTruthy();
    expect(screen.queryByRole("heading", { level: 2 })).toBeNull();
  } finally {
    query.clear();
  }
});

it("collapses channel and plugin groups by default when there are more than 3 groups", async () => {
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

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
  try {
    fireEvent.click(getSourceTab(toolsChinese.channel));
    for (const i of [1, 2, 3, 4]) {
      expect(await screen.findByRole("button", { name: new RegExp(`Channel ${i}`), expanded: false })).toBeTruthy();
    }
    expect(screen.queryByText("ch_1.action")).toBeNull();

    fireEvent.click(getSourceTab(toolsChinese.plugin));
    for (const i of [1, 2, 3, 4]) {
      expect(await screen.findByRole("button", { name: new RegExp(`pkg_${i}`), expanded: false })).toBeTruthy();
    }
    expect(screen.queryByText("pkg_1.run")).toBeNull();
  } finally {
    query.clear();
  }
});

it("auto-expands matching groups during search and restores prior expand/collapse state when cleared", async () => {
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

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
  try {
    expect(await screen.findByText("calendar.create_event")).toBeTruthy();
    expect(screen.queryByText("doc.list")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.channel}`), expanded: true }));
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.channel}`), expanded: false })).toBeTruthy();
    expect(screen.queryByText("calendar.create_event")).toBeNull();

    const search = screen.getByRole("searchbox");
    fireEvent.change(search, { target: { value: "doc.list" } });
    expect(await screen.findByText("doc.list")).toBeTruthy();
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.builtin}`), expanded: true })).toBeTruthy();
    expect(screen.queryByText("notify_ops")).toBeNull();
    expect(screen.queryByText("crm.score_lead")).toBeNull();

    fireEvent.change(search, { target: { value: "calendar" } });
    expect(await screen.findByText("calendar.create_event")).toBeTruthy();
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.channel}`), expanded: true })).toBeTruthy();
    expect(screen.queryByText("doc.list")).toBeNull();

    fireEvent.change(search, { target: { value: "no_such_tool_zzz" } });
    expect(await screen.findByText(toolsChinese.empty)).toBeTruthy();

    fireEvent.change(search, { target: { value: "" } });
    expect(await screen.findByText("notify_ops")).toBeTruthy();
    expect(screen.getByText("crm.score_lead")).toBeTruthy();
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.builtin}`), expanded: false })).toBeTruthy();
    expect(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.channel}`), expanded: false })).toBeTruthy();
    expect(screen.queryByText("doc.list")).toBeNull();
    expect(screen.queryByText("calendar.create_event")).toBeNull();
  } finally {
    query.clear();
  }
});

it("supports custom tool create, edit, delete, keyboard menu, and custom tab empty CTA", async () => {
  let customTools: Array<{ id: string; name: string; description?: string; builtin: boolean; template: string; config?: Record<string, unknown>; readOnly?: boolean }> = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/tooltemplates") return ok({ items: [{ id: "httptool", name: "HTTP" }] });
    if (path === "/api/v1/tools") return ok({ items: customTools, pagination: {} });
    return ok({ items: [], pagination: {} });
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (_path: string, options?: unknown) => {
    const body = (options as { body: { id: string; template: string; name?: string; description: string; config: Record<string, unknown> } }).body;
    customTools = [{ id: body.id, name: body.name || body.id, description: body.description, builtin: false, template: body.template, config: body.config, readOnly: false }];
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

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
  try {
    expect(await screen.findByText(toolsChinese.empty)).toBeTruthy();
    expect(screen.getAllByRole("button", { name: toolsChinese.create })).toHaveLength(1);

    fireEvent.click(getSourceTab(toolsChinese.customHttp));
    expect(screen.getAllByRole("button", { name: toolsChinese.create })).toHaveLength(2);

    fireEvent.click(getSourceTab(toolsChinese.all));
    fireEvent.click(screen.getByRole("button", { name: toolsChinese.create }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByRole("option", { name: "HTTP（httptool）" });
    fireEvent.change(dialog.getByRole("combobox"), { target: { value: "httptool" } });
    const config = { url: "https://example.invalid/hook", method: "POST", inputSchema: { type: "object" }, readOnly: false };
    fireEvent.change(dialog.getByLabelText(/配置（JSON）/), { target: { value: JSON.stringify(config) } });
    const id = dialog.getByRole("textbox", { name: /^ID/ });
    fireEvent.change(id, { target: { value: "my-tool" } });
    fireEvent.click(dialog.getByRole("button", { name: "保存" }));
    expect((await dialog.findByRole("alert")).textContent).toBe("ID 需小写字母开头，仅含小写字母、数字或下划线，最长 64 字节");
    expect(post).not.toHaveBeenCalled();

    fireEvent.change(id, { target: { value: "my_tool" } });
    fireEvent.click(dialog.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/tools", { body: { id: "my_tool", template: "httptool", name: undefined, description: "", config } }));

    expect(await screen.findByText("my_tool")).toBeTruthy();

    const row = screen.getByRole("row", { name: /my_tool/ });
    fireEvent.keyDown(row, { key: "F10", shiftKey: true });
    const menu = within(await screen.findByRole("menu"));
    fireEvent.click(menu.getByRole("menuitem", { name: "编辑 my_tool" }));
    const editDialog = within(await screen.findByRole("dialog"));
    fireEvent.change(editDialog.getByLabelText(/^名称/), { target: { value: "Updated Ops" } });
    fireEvent.click(editDialog.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(put).toHaveBeenCalled());
    expect(await screen.findByText("Updated Ops")).toBeTruthy();

    fireEvent.click(getSourceTab(toolsChinese.customHttp));
    expect(screen.getByText("Updated Ops")).toBeTruthy();
    const customRow = screen.getByRole("row", { name: /Updated Ops/ });
    fireEvent.keyDown(customRow, { key: "F10", shiftKey: true });
    const deleteMenu = within(await screen.findByRole("menu"));
    fireEvent.click(deleteMenu.getByRole("menuitem", { name: "删除 my_tool" }));
    const confirmDialog = within(await screen.findByRole("alertdialog"));
    fireEvent.click(confirmDialog.getByRole("button", { name: toolsChinese.deleteAction }));
    await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/tools/{id}", { params: { path: { id: "my_tool" } } }));
    expect(await screen.findByText(toolsChinese.empty)).toBeTruthy();
  } finally {
    query.clear();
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
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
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

it("TestS12ToolTitlesWeb", async () => {
  const items = [
    { id: "call", name: "Call tool", domain: "discovery", description: "Call an explicitly named JSON tool exactly once.", builtin: true, chatDirect: true, readOnly: false, managementOnly: true },
    { id: "search", name: "Search tools", domain: "discovery", description: "Find tools by keywords or exact names.", builtin: true, chatDirect: true, readOnly: true, managementOnly: true },
    { id: "doc.read", name: "Read document", domain: "doc", description: "Read a Library document.", builtin: true, readOnly: true, managementOnly: false },
    { id: "opaque_fixture", name: "Source fallback", domain: "system", builtin: true, readOnly: true, managementOnly: false },
    { id: "custom_empty", name: "Custom title", domain: "httptool", builtin: false, readOnly: true, managementOnly: false },
    { id: "call_configured", name: "Configured title", domain: "httptool", description: "Configured description.", builtin: false, readOnly: true, managementOnly: false },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/tools") return ok({ items, pagination: { has_more_before: false, has_more_after: false } });
    return ok({ items: [], pagination: {} });
  });
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const writeText = vi.fn().mockResolvedValue(undefined);
  const previousClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
  try {
    const { shared, sharedEnglish } = await import("@/locales/shared");
    expect(shared.toolTitles.call).toBe("调用工具");
    expect(sharedEnglish.toolTitles.call).toBe("Call tool");
    expect(await screen.findByText("Custom title")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: new RegExp(`^${toolsChinese.builtin}`), expanded: false }));
    const title = await screen.findByText("Read document");
    expect(screen.queryByText("调用工具")).toBeNull();
    expect(screen.queryByText("搜索工具")).toBeNull();
    expect(screen.getByText("Source fallback")).toBeTruthy();
    expect(screen.getByText("opaque_fixture").parentElement?.firstElementChild?.textContent).toBe("Source fallback");
    expect(screen.getAllByText("Read a Library document.")).toHaveLength(1);
    fireEvent.click(title);
    const dialog = within(await screen.findByRole("dialog"));
    expect(await dialog.findByRole("heading", { name: "Read document" })).toBeTruthy();
    expect(dialog.getByText(toolsChinese.readOnly).className).not.toContain("success");
    expect(screen.getAllByText("Read a Library document.")).toHaveLength(2);
    expect(dialog.getByText("doc.read")).toBeTruthy();
    expect(dialog.getByText("技术信息")).toBeTruthy();
    expect(screen.queryByText("无描述")).toBeNull();
    fireEvent.click(dialog.getByText("技术信息"));
    fireEvent.click(dialog.getByRole("button", { name: "复制工具 ID" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("doc.read"));
    fireEvent.click(screen.getByRole("button", { name: "关闭" }));
    fireEvent.click(screen.getByText("opaque_fixture"));
    const fallback = within(await screen.findByRole("dialog"));
    expect(fallback.getByRole("heading", { name: "Source fallback" })).toBeTruthy();
    expect(screen.queryByText("无描述")).toBeNull();
    fireEvent.click(fallback.getByRole("button", { name: "关闭" }));
    fireEvent.click(screen.getByText("Custom title"));
    const missingDescription = within(await screen.findByRole("dialog"));
    expect(missingDescription.getByRole("heading", { name: "Custom title" })).toBeTruthy();
    expect(screen.queryByText("无描述")).toBeNull();
    fireEvent.click(missingDescription.getByRole("button", { name: "关闭" }));
    expect(screen.queryByRole("button", { name: "帮助" })).toBeNull();
  } finally {
    query.clear();
    if (previousClipboard) Object.defineProperty(navigator, "clipboard", previousClipboard);
    else Reflect.deleteProperty(navigator, "clipboard");
  }
});

it("TestS12ToolsReadStatesWeb", async () => {
  let mode = "pending";
  let releaseTools: ((result: never) => void) | undefined;
  vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/tools" && mode === "pending") return new Promise(resolve => { releaseTools = resolve; }) as never;
    if (path === "/api/v1/tools" && mode === "forbidden") return { error: { code: "common.permission_denied", message: "Tool list forbidden." }, response: new Response(null, { status: 403 }) } as never;
    if (path === "/api/v1/tools") return ok({ items: [{ id: "doc.read", name: "Read document", domain: "doc", builtin: true, managementOnly: false }], pagination: { has_more_before: false, has_more_after: false } });
    return ok({ items: [], pagination: {} });
  });
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><ToolsPage /></QueryClientProvider>);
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

it("filters out agentVisible:false plugin tools, shows read-only/writable chips, and navigates to plugin detail tools tab from source badge", async () => {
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

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const toolsRoute = createRoute({ getParentRoute: () => root, path: "/settings/tools", component: ToolsPage });
  const pluginDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({ tab: typeof s.tab === "string" ? s.tab : undefined }),
    component: () => <div data-plugin-detail-target="">Plugin Detail Target</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([toolsRoute, pluginDetailRoute]),
    history: createMemoryHistory({ initialEntries: ["/settings/tools"] }),
  });

  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  try {
    expect(await screen.findByText("analyze-range")).toBeTruthy();
    expect(screen.getByText("push-digest")).toBeTruthy();
    expect(screen.queryByText("internal-sync")).toBeNull();
    expect(screen.queryByText(/ui\.server|页面接口/)).toBeNull();

    const analyzeRow = screen.getByRole("row", { name: /analyze-range/ });
    expect(within(analyzeRow).getByText(toolsChinese.readOnly)).toBeTruthy();
    const pushRow = screen.getByRole("row", { name: /push-digest/ });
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
