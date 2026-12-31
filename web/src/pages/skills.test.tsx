// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createBrowserHistory, createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client, type Skill } from "@/lib/api";
import { skillKeys } from "@/lib/tools-query";
import { chooseLocale } from "@/locales/locale-state";
import { operationsControlsEnglish } from "@/locales/operations-controls";
import { formatMessage } from "@/locales/format-message";
import { skillsChinese, skillsEnglish } from "@/locales/skills";
import { SkillDetailPage, SkillNewPage } from "./skill-detail";
import SkillsPage from "./skills";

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
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

const sampleSkills: Skill[] = [
  {
    id: "analyze-summary",
    name: "Analyze Summary",
    description: "Built-in methodology",
    content: "# Custom builtin body",
    source: "builtin",
    disabled: false,
    overridden: true,
    readOnly: false,
    createdAt: "2026-12-13T10:00:00Z",
    updatedAt: "2026-12-13T11:00:00Z",
  },
  {
    id: "builtin-clean",
    name: "Clean Builtin",
    description: "Unmodified builtin",
    content: "# Default body",
    source: "builtin",
    disabled: true,
    overridden: false,
    readOnly: false,
  },
  {
    id: "agent_learned",
    name: "Agent Learned",
    description: "Captured in chat",
    content: "Follow checklist",
    source: "agent",
    disabled: false,
    overridden: false,
    readOnly: false,
    createdAt: "2026-12-13T09:00:00Z",
    updatedAt: "2026-12-13T09:30:00Z",
  },
  {
    id: "reply_style",
    name: "Reply Style",
    description: "User custom rule",
    content: "Be concise.",
    source: "user",
    disabled: false,
    overridden: false,
    readOnly: false,
    createdAt: "2026-12-13T08:00:00Z",
    updatedAt: "2026-12-13T08:30:00Z",
  },
  {
    id: "acme.triage",
    name: "Plugin Triage",
    description: "Shipped by plugin",
    content: "# Plugin Triage\nCheck priority.",
    source: "plugin",
    origin: "acme",
    originID: "acme",
    readOnly: true,
    disabled: false,
    overridden: false,
  },
  {
    id: "channel.ch_01k00000000000000000000001.reply",
    name: "Channel Reply",
    description: "Shipped by channel",
    content: "# Channel Reply\nStay polite.",
    source: "channel",
    origin: "Discord Work",
    originID: "ch_01k00000000000000000000001",
    readOnly: true,
    offline: true,
    disabled: false,
    overridden: false,
  },
  {
    id: "channel.ch_tg.format",
    name: "Telegram Format",
    description: "Telegram formatting rules",
    content: "# Telegram Format\nUse clean bullets.",
    source: "channel",
    origin: "Telegram Support",
    originID: "ch_tg",
    readOnly: true,
    offline: false,
    disabled: false,
    overridden: false,
  },
];

function mountSkillsRouter(initialEntry = "/ai/skills", useBrowserHistory = false) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute({ component: Outlet });
  const skillsRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/skills",
    validateSearch: (s: Record<string, unknown>) => ({
      edit: typeof s.edit === "string" ? s.edit : undefined,
      channel: typeof s.channel === "string" ? s.channel : undefined,
    }),
    component: SkillsPage,
  });
  const skillNewRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/skills/new",
    component: SkillNewPage,
  });
  const skillDetailRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/skills/$skillID",
    validateSearch: (s: Record<string, unknown>) => ({
      edit: s.edit === 1 || s.edit === "1" ? "1" : undefined,
    }),
    component: SkillDetailPage,
  });
  const pluginRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({ tab: typeof s.tab === "string" ? s.tab : undefined }),
    component: () => <div>Plugin Skills Tab</div>,
  });
  const channelRoute = createRoute({
    getParentRoute: () => root,
    path: "/channels/$channelID",
    component: () => <div>Channel Page</div>,
  });
  if (useBrowserHistory) {
    window.history.replaceState(null, "", initialEntry);
  }
  const router = createRouter({
    routeTree: root.addChildren([skillsRoute, skillNewRoute, skillDetailRoute, pluginRoute, channelRoute]),
    history: useBrowserHistory ? createBrowserHistory() : createMemoryHistory({ initialEntries: [initialEntry] }),
  });
  const rendered = render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { query, router, ...rendered };
}

it("navigates to full-page skill creator in English with zero modal dialogs", async () => {
  chooseLocale("en");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels") return reply({ items: [], pagination: {} });
    return reply({ items: [], pagination: {} });
  });
  const { query, router, container } = mountSkillsRouter("/ai/skills");
  try {
    const createBtn = await screen.findByRole("button", { name: skillsEnglish.createSkill });
    expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
    expect(container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
    fireEvent.click(createBtn);
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/new"));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByRole("textbox", { name: skillsEnglish.content })).toBeTruthy();
    expect(container.querySelector("[data-settings-sticky-footer]")).not.toBeNull();
  } finally {
    query.clear();
  }
});

it("previews Markdown headings and content on the dedicated new skill page and submits via POST /api/v1/skills", async () => {
  const created: Skill = {
    id: "reply_brief",
    name: "简短回复",
    description: "测试",
    content: "## 步骤\n\n1. 回复要简短",
    source: "user",
    readOnly: false,
    disabled: false,
    overridden: false,
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(created);
    return reply({ items: [], pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply(created));

  const { query, router } = mountSkillsRouter("/ai/skills/new");
  try {
    const idInput = await screen.findByLabelText(/^ID/);
    const nameInput = screen.getByLabelText(/^名称/);
    const bodyInput = screen.getByRole("textbox", { name: skillsChinese.content });
    fireEvent.change(idInput, { target: { value: "reply_brief" } });
    fireEvent.change(nameInput, { target: { value: "简短回复" } });
    fireEvent.change(bodyInput, { target: { value: "## 步骤\n\n1. 回复要简短" } });
    fireEvent.click(screen.getByRole("button", { name: skillsChinese.preview }));
    expect(await screen.findByRole("heading", { name: "步骤", level: 2 })).toBeTruthy();
    expect(screen.getByRole("listitem").textContent).toBe("回复要简短");

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.create }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/skills", {
        body: { id: "reply_brief", name: "简短回复", description: "", content: "## 步骤\n\n1. 回复要简短" },
      });
    });
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/reply_brief"));
  } finally {
    query.clear();
  }
});

it("renders two-line left-aligned skill names without descriptions, avoids after:inset-0, hides updated column below 1000px, and filters by source and channel", async () => {
  chooseLocale("en");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels") {
      return reply({
        items: [
          { id: "ch_01k00000000000000000000001", type: "discord", name: "Discord Work", online: false },
          { id: "ch_tg", type: "telegram", name: "Telegram Support", online: true },
        ],
        pagination: {},
      });
    }
    return reply({ items: sampleSkills, pagination: {} });
  });
  const { query, router, container } = mountSkillsRouter("/ai/skills");
  try {
    expect(await screen.findByText("Analyze Summary")).toBeTruthy();
    expect(screen.getByText("/analyze-summary")).toBeTruthy();
    expect(screen.queryByText("Built-in methodology")).toBeNull();
    expect(screen.queryByText("User custom rule")).toBeNull();

    const nameBtn = screen.getByRole("button", { name: formatMessage(skillsEnglish.viewRow, { name: "Analyze Summary" }) });
    expect(nameBtn.className).toContain("text-left");
    expect(nameBtn.className).toContain("truncate");
    expect(nameBtn.className).not.toContain("after:inset-0");
    expect(container.querySelector("[class*='after:inset-0']")).toBeNull();

    const updatedHeader = screen.getByRole("columnheader", { name: skillsEnglish.updated });
    expect(updatedHeader.className).toContain("hidden");
    expect(updatedHeader.className).toContain("min-[1000px]:table-cell");

    const cleanRow = screen.getByText("Clean Builtin").closest("tr")!;
    expect(cleanRow.textContent).toContain("—");
    expect(within(cleanRow).getByText("Built-in")).toBeTruthy();

    const overriddenRow = screen.getByText("Analyze Summary").closest("tr")!;
    expect(within(overriddenRow).getByText("Built-in")).toBeTruthy();
    expect(within(overriddenRow).getByText("Customized")).toBeTruthy();

    const pageRoot = container.querySelector("[data-page-content]")!;
    fireEvent.click(pageRoot);
    expect(router.state.location.pathname).toBe("/ai/skills");

    const filterGroup = screen.getByRole("group");
    fireEvent.click(within(filterGroup).getByRole("button", { name: /^Built-in/ }));
    expect(screen.getByText("Analyze Summary")).toBeTruthy();
    expect(screen.queryByText("Agent Learned")).toBeNull();
    fireEvent.click(within(filterGroup).getByRole("button", { name: /^All/ }));

    const channelSelect = screen.getByRole("combobox", { name: skillsEnglish.channelFilter });
    fireEvent.click(channelSelect);
    fireEvent.click(await screen.findByRole("option", { name: /Telegram Support/ }));
    await waitFor(() => expect((router.state.location.search as { channel?: string }).channel).toBe("ch_tg"));
    expect(screen.getByText("Telegram Format")).toBeTruthy();
    expect(screen.queryByText("Channel Reply")).toBeNull();
    expect(screen.queryByText("Analyze Summary")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: skillsEnglish.clearChannelFilter }));
    await waitFor(() => expect((router.state.location.search as { channel?: string }).channel).toBeUndefined());
    expect(screen.getByText("Analyze Summary")).toBeTruthy();
    expect(screen.getByText("Channel Reply")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("filters plugin and channel skills, toggles switch without navigating, and opens full-page read-only skill reader", async () => {
  chooseLocale("en");
  const pluginSkill = sampleSkills.find((s) => s.source === "plugin")!;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(pluginSkill);
    if (path === "/api/v1/channels") return reply({ items: [], pagination: {} });
    return reply({ items: sampleSkills, pagination: {} });
  });
  const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(reply({ ...pluginSkill, disabled: true }));
  const { query, router } = mountSkillsRouter("/ai/skills");
  try {
    const pluginRow = (await screen.findByText("Plugin Triage")).closest("tr")!;
    expect(within(pluginRow).getByText("Plugin · acme")).toBeTruthy();

    const channelRow = screen.getByText("Channel Reply").closest("tr")!;
    expect(within(channelRow).getByText("Channel · Discord Work")).toBeTruthy();
    expect(within(channelRow).getByText("Offline")).toBeTruthy();

    const pluginSwitch = within(pluginRow).getByRole("switch");
    expect(pluginSwitch.getAttribute("data-state")).toBe("checked");
    fireEvent.click(pluginSwitch);
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith("/api/v1/skills/{id}", {
        params: { path: { id: "acme.triage" } },
        body: { disabled: true },
      });
    });
    expect(router.state.location.pathname).toBe("/ai/skills");

    const disabledRow = screen.getByText("Clean Builtin").closest("tr")!;
    const disabledSwitch = within(disabledRow).getByRole("switch");
    expect(disabledSwitch.getAttribute("data-state")).toBe("unchecked");
    fireEvent.click(disabledSwitch);
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith("/api/v1/skills/{id}", {
        params: { path: { id: "builtin-clean" } },
        body: { disabled: false },
      });
    });
    expect(router.state.location.pathname).toBe("/ai/skills");

    const pluginMenuBtn = screen.getByRole("button", {
      name: formatMessage(operationsControlsEnglish.actionsFor, { name: "Plugin Triage" }),
    });
    fireEvent.pointerDown(pluginMenuBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(screen.queryByRole("menuitem", { name: skillsEnglish.deleteAction })).toBeNull();
    const viewItem = await screen.findByRole("menuitem", { name: "View" });
    fireEvent.click(viewItem);

    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/acme.triage"));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByText("Plugin · acme")).toBeTruthy();
    expect(screen.getByText(skillsEnglish.readOnlyBadge)).toBeTruthy();
    expect(screen.queryByRole("button", { name: skillsEnglish.save })).toBeNull();
    const rawBtn = screen.getByRole("button", { name: "Raw" });
    fireEvent.click(rawBtn);
    expect(screen.getByText(/Check priority\./)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("resets overridden builtin skill from row menu and from full-page editor with confirmation", async () => {
  chooseLocale("en");
  const resetResp: Skill = {
    ...sampleSkills[0],
    content: "# Restored default body",
    overridden: false,
    createdAt: undefined,
    updatedAt: undefined,
  };
  let detailSkill: Skill = sampleSkills[0];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(detailSkill);
    if (path === "/api/v1/channels") return reply({ items: [], pagination: {} });
    return reply({ items: sampleSkills, pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockImplementation(async () => {
    detailSkill = resetResp;
    return reply(resetResp);
  });
  const { query, router } = mountSkillsRouter("/ai/skills");
  try {
    await screen.findByText("Analyze Summary");

    const builtinMenuBtn = screen.getByRole("button", {
      name: formatMessage(operationsControlsEnglish.actionsFor, { name: "Analyze Summary" }),
    });
    fireEvent.pointerDown(builtinMenuBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(screen.queryByRole("menuitem", { name: skillsEnglish.deleteAction })).toBeNull();
    fireEvent.click(await screen.findByRole("menuitem", { name: /Reset to default/ }));
    const alertDialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(alertDialog).getByRole("button", { name: /^Reset/ }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/skills/{id}/reset", {
        params: { path: { id: "analyze-summary" } },
      });
    });

    detailSkill = sampleSkills[0];
    postSpy.mockClear();
    fireEvent.click(screen.getByRole("button", { name: formatMessage(skillsEnglish.viewRow, { name: "Analyze Summary" }) }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/analyze-summary"));
    expect(await screen.findByText("Customized")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: skillsEnglish.editAction }));
    fireEvent.click(await screen.findByRole("button", { name: "Reset to default" }));
    const pageConfirm = await screen.findByRole("alertdialog");
    fireEvent.click(within(pageConfirm).getByRole("button", { name: /^Reset/ }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/skills/{id}/reset", {
        params: { path: { id: "analyze-summary" } },
      });
    });
    await waitFor(() => {
      expect((screen.getByRole("textbox", { name: skillsEnglish.content }) as HTMLTextAreaElement).value).toBe("# Restored default body");
    });
  } finally {
    query.clear();
  }
});

it("detaches a plugin skill from full-page detail via confirm dialog and navigates to the new editable copy", async () => {
  const pluginSkill: Skill = {
    id: "daily-chat-analyst.daily-brief",
    name: "每日摘要",
    description: "按模板整理群聊日报",
    content: "# 每日摘要\n\n按要点汇总。",
    source: "plugin",
    origin: "daily-chat-analyst",
    originID: "daily-chat-analyst",
    readOnly: true,
    disabled: false,
    overridden: false,
    pluginReferenceCount: 2,
  };
  const copiedSkill: Skill = {
    id: "daily_brief_copy",
    name: "每日摘要 副本",
    description: "按模板整理群聊日报",
    content: "# 每日摘要\n\n按要点汇总。",
    source: "user",
    readOnly: false,
    disabled: false,
    overridden: false,
  };

  let currentSkills: Skill[] = [pluginSkill];
  vi.spyOn(client, "GET").mockImplementation(async (path: string, init?: { params?: { path?: { id?: string } } }) => {
    if (path === "/api/v1/skills/{id}") {
      const id = init?.params?.path?.id;
      return reply(id === copiedSkill.id ? copiedSkill : pluginSkill);
    }
    if (path === "/api/v1/channels") return reply({ items: [], pagination: {} });
    return reply({ items: currentSkills, pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}/detach") {
      currentSkills = [copiedSkill, { ...pluginSkill, disabled: true }];
      return reply({ skill: copiedSkill, disabledOriginalID: pluginSkill.id });
    }
    return reply({});
  });
  const toastSpy = vi.spyOn(toast, "success");

  const { query, router } = mountSkillsRouter("/ai/skills");
  try {
    expect(await screen.findByText("每日摘要")).toBeTruthy();
    expect(screen.getByText("/daily-chat-analyst.daily-brief")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /插件 · daily-chat-analyst/ }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/installed/daily-chat-analyst");
      expect((router.state.location.search as { tab?: string }).tab).toBe("skills");
    });

    await router.navigate({ to: "/ai/skills/$skillID", params: { skillID: pluginSkill.id } });
    fireEvent.click(await screen.findByRole("button", { name: skillsChinese.copyToMySkills }));
    const confirmDialog = await screen.findByRole("dialog", { name: "复制「每日摘要」？" });
    expect(confirmDialog.textContent).toContain("同插件内有 2 个启用中的 Bot 或规则正在引用原技能。");
    fireEvent.click(within(confirmDialog).getByRole("button", { name: "复制" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/skills/{id}/detach", {
        params: { path: { id: "daily-chat-analyst.daily-brief" } },
      });
    });
    expect(toastSpy).toHaveBeenCalledWith("已复制，插件原版已停用");
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/daily_brief_copy"));
    expect(await screen.findByDisplayValue("每日摘要 副本")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("skills footer LoadMore count reflects active channel filter rather than unfiltered total", async () => {
  const skills: Skill[] = [
    { id: "user_1", name: "自定义一", description: "", content: "", source: "user", readOnly: false, disabled: false, overridden: false },
    { id: "user_2", name: "自定义二", description: "", content: "", source: "user", readOnly: false, disabled: false, overridden: false },
    { id: "builtin_1", name: "内置一", description: "", content: "", source: "builtin", readOnly: false, disabled: false, overridden: false },
    { id: "ch_a_skill", name: "通道 A 技能", description: "", content: "", source: "channel", origin: "微信工作号", originID: "ch_a", readOnly: true, disabled: false, overridden: false },
    { id: "ch_b_skill", name: "通道 B 技能", description: "", content: "", source: "channel", origin: "飞书", originID: "ch_b", readOnly: true, disabled: false, overridden: false },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels") {
      return reply({
        items: [
          { id: "ch_a", type: "wechat", name: "微信工作号", online: true },
          { id: "ch_b", type: "feishu", name: "飞书", online: true },
        ],
        pagination: {},
      });
    }
    return reply({ items: skills, pagination: {} });
  });

  const { query } = mountSkillsRouter("/ai/skills?channel=ch_a");
  try {
    expect(await screen.findByText("通道 A 技能")).toBeTruthy();
    expect(screen.queryByText("自定义一")).toBeNull();
    expect(screen.getByText("已显示 1")).toBeTruthy();
    expect(screen.queryByText("已显示 5")).toBeNull();
  } finally {
    query.clear();
  }
});

it("Pack C: read-only skill detail strips YAML frontmatter in preview, keeps it in raw, places toggle in section header, and shows labeled topbar button", async () => {
  const skillWithFrontmatter: Skill = {
    id: "acme.escalation",
    name: "客户工单升级 SOP",
    description: "SLA 升级处理",
    content: "---\nname: acme-escalation\ndescription: hidden frontmatter\n---\n\n## 处理步骤\n\n1. 先查工单等级。",
    source: "plugin",
    origin: "acme",
    originID: "acme",
    readOnly: true,
    disabled: false,
    overridden: false,
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(skillWithFrontmatter);
    return reply({ items: [], pagination: {} });
  });

  const { query } = mountSkillsRouter("/ai/skills/acme.escalation");
  try {
    expect(await screen.findByRole("heading", { level: 2, name: "客户工单升级 SOP" })).toBeTruthy();
    const pluginLink = screen.getByRole("link", { name: skillsChinese.viewPlugin });
    expect(pluginLink.textContent).toContain(skillsChinese.viewPlugin);

    expect(await screen.findByRole("heading", { level: 2, name: "处理步骤" })).toBeTruthy();
    expect(screen.queryByText(/hidden frontmatter/)).toBeNull();

    const bodyHeading = screen.getByRole("heading", { name: skillsChinese.body });
    const bodySection = bodyHeading.closest("section")!;
    const viewGroup = within(bodySection).getByRole("group", { name: skillsChinese.bodyViewMode });
    fireEvent.click(within(viewGroup).getByRole("button", { name: skillsChinese.rawContent }));

    expect(await screen.findByText(/hidden frontmatter/)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("Polish Pack 1: editable skill opens Preview-first with overflow guards, enters edit on demand, returns to Preview on Cancel/Save, and supports ?edit=1 from row menu", async () => {
  let currentSkill: Skill = {
    id: "reply_style",
    name: "回复风格",
    description: "保持简洁",
    content: "---\nname: reply_style\n---\n\n## 核心原则\n\n```txt\nhttps://example.com/very-long-unbroken-line-for-overflow-protection\n```",
    source: "user",
    readOnly: false,
    disabled: false,
    overridden: false,
    createdAt: "2026-12-13T08:00:00Z",
    updatedAt: "2026-12-13T08:30:00Z",
  };

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(currentSkill);
    if (path === "/api/v1/channels") return reply({ items: [], pagination: {} });
    return reply({ items: [currentSkill], pagination: {} });
  });
  const putSpy = vi.spyOn(client, "PUT").mockImplementation(async (_path: string, init?: { body?: { name?: string; description?: string; content?: string; disabled?: boolean } }) => {
    currentSkill = {
      ...currentSkill,
      ...(init?.body ?? {}),
      updatedAt: "2026-12-13T09:00:00Z",
    };
    return reply(currentSkill);
  });

  const { query, router, container } = mountSkillsRouter("/ai/skills");
  try {
    const titleBtn = await screen.findByRole("button", { name: formatMessage(skillsChinese.viewRow, { name: "回复风格" }) });
    fireEvent.click(titleBtn);
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/reply_style"));

    expect(await screen.findByRole("heading", { level: 2, name: "核心原则" })).toBeTruthy();
    expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull();
    expect(screen.queryByText(skillsChinese.readOnlyBadge)).toBeNull();

    const previewContainer = container.querySelector<HTMLElement>("[data-skill-markdown-preview]");
    expect(previewContainer).not.toBeNull();
    expect(previewContainer!.className).toContain("min-w-0");
    expect(previewContainer!.className).toContain("max-w-full");
    expect(previewContainer!.className).toContain("overflow-x-auto");
    expect(previewContainer!.className).toContain("[&_pre]:max-w-full");
    expect(previewContainer!.className).toContain("[&_pre]:overflow-x-auto");
    expect(previewContainer!.className).toContain("[&_table]:max-w-full");

    const editBtn = screen.getByRole("button", { name: skillsChinese.editAction });
    fireEvent.click(editBtn);
    const bodyTextarea = await screen.findByRole("textbox", { name: skillsChinese.content });
    expect((bodyTextarea as HTMLTextAreaElement).value).toContain("## 核心原则");

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.preview }));
    const editPreviewContainer = container.querySelector<HTMLElement>("[data-skill-markdown-preview]");
    expect(editPreviewContainer).not.toBeNull();
    expect(editPreviewContainer!.className).toContain("min-w-0");
    expect(editPreviewContainer!.className).toContain("overflow-x-auto");

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.cancel }));
    expect(router.state.location.pathname).toBe("/ai/skills/reply_style");
    expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull();
    expect(await screen.findByRole("button", { name: skillsChinese.editAction })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.editAction }));
    const textareaAgain = await screen.findByRole("textbox", { name: skillsChinese.content });
    fireEvent.change(textareaAgain, { target: { value: "## 更新后的原则\n\n更清晰。" } });
    fireEvent.click(screen.getByRole("button", { name: skillsChinese.save }));
    await waitFor(() => expect(putSpy).toHaveBeenCalled());
    await waitFor(() => expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull());
    expect(router.state.location.pathname).toBe("/ai/skills/reply_style");
    expect(await screen.findByRole("heading", { level: 2, name: "更新后的原则" })).toBeTruthy();

    await router.navigate({ to: "/ai/skills" });
    await screen.findByText("回复风格");
    const menuBtn = screen.getByRole("button", { name: "回复风格 的操作" });
    fireEvent.pointerDown(menuBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: skillsChinese.editAction }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/reply_style"));
    expect((router.state.location.search as { edit?: string }).edit).toBe("1");
    expect(await screen.findByRole("textbox", { name: skillsChinese.content })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.cancel }));
    await waitFor(() => expect((router.state.location.search as { edit?: string }).edit).toBeUndefined());
    expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull();
    expect(await screen.findByRole("button", { name: skillsChinese.editAction })).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("M1: exiting ?edit=1 via Cancel or Save does not leave dirty-leave-guard or beforeunload bypassed on subsequent edits", async () => {
  let currentSkill: Skill = {
    id: "reply_style",
    name: "回复风格",
    description: "保持简洁",
    content: "# 原正文",
    source: "user",
    readOnly: false,
    disabled: false,
    overridden: false,
    updatedAt: "2026-12-13T08:30:00Z",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(currentSkill);
    if (path === "/api/v1/channels") return reply({ items: [], pagination: {} });
    return reply({ items: [currentSkill], pagination: {} });
  });
  vi.spyOn(client, "PUT").mockImplementation(async (_path: string, init?: { body?: { name?: string; description?: string; content?: string; disabled?: boolean } }) => {
    currentSkill = { ...currentSkill, ...(init?.body ?? {}), updatedAt: "2026-12-13T09:00:00Z" };
    return reply(currentSkill);
  });

  const { query, router } = mountSkillsRouter("/ai/skills/reply_style?edit=1", true);
  try {
    await screen.findByRole("textbox", { name: skillsChinese.content });
    fireEvent.click(screen.getByRole("button", { name: skillsChinese.cancel }));
    await waitFor(() => expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull());

    fireEvent.click(await screen.findByRole("button", { name: skillsChinese.editAction }));
    const textareaAfterCancel = await screen.findByRole("textbox", { name: skillsChinese.content });
    fireEvent.change(textareaAfterCancel, { target: { value: "# 新草稿 1" } });

    const beforeUnload1 = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(beforeUnload1);
    expect(beforeUnload1.defaultPrevented).toBe(true);

    void router.navigate({ to: "/ai/skills" });
    const guardDialog1 = await screen.findByRole("alertdialog");
    fireEvent.click(within(guardDialog1).getByRole("button", { name: skillsChinese.cancel }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(router.state.location.pathname).toBe("/ai/skills/reply_style");

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.save }));
    await waitFor(() => expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull());

    await router.navigate({ to: "/ai/skills/$skillID", params: { skillID: "reply_style" }, search: { edit: "1" } });
    const textareaViaEdit = await screen.findByRole("textbox", { name: skillsChinese.content });
    fireEvent.change(textareaViaEdit, { target: { value: "# 保存后再次编辑" } });
    fireEvent.click(screen.getByRole("button", { name: skillsChinese.save }));
    await waitFor(() => expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull());

    fireEvent.click(await screen.findByRole("button", { name: skillsChinese.editAction }));
    const textareaAfterSave = await screen.findByRole("textbox", { name: skillsChinese.content });
    fireEvent.change(textareaAfterSave, { target: { value: "# 再次修改未保存" } });

    const beforeUnload2 = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(beforeUnload2);
    expect(beforeUnload2.defaultPrevented).toBe(true);

    void router.navigate({ to: "/ai/skills" });
    const guardDialog2 = await screen.findByRole("alertdialog");
    expect(guardDialog2).toBeTruthy();
    fireEvent.click(within(guardDialog2).getByRole("button", { name: "放弃并离开" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills"));
  } finally {
    query.clear();
    window.history.replaceState(null, "", "/");
  }
});

it("M2: clicking Cancel on a dirty edit form prompts confirmation, keeps draft on dismiss, and returns to Preview on confirm", async () => {
  const skill: Skill = {
    id: "reply_style",
    name: "回复风格",
    description: "保持简洁",
    content: "# 原正文",
    source: "user",
    readOnly: false,
    disabled: false,
    overridden: false,
  };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(skill);
    return reply({ items: [skill], pagination: {} });
  });

  const { query, router } = mountSkillsRouter("/ai/skills/reply_style");
  try {
    fireEvent.click(await screen.findByRole("button", { name: skillsChinese.editAction }));
    const textarea = (await screen.findByRole("textbox", { name: skillsChinese.content })) as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "# 未保存草稿" } });

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.cancel }));
    const confirmDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirmDlg).getByRole("button", { name: skillsChinese.cancel }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect((screen.getByRole("textbox", { name: skillsChinese.content }) as HTMLTextAreaElement).value).toBe("# 未保存草稿");

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.cancel }));
    const confirmDlg2 = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirmDlg2).getByRole("button", { name: "放弃并离开" }));
    await waitFor(() => expect(screen.queryByRole("textbox", { name: skillsChinese.content })).toBeNull());
    expect(router.state.location.pathname).toBe("/ai/skills/reply_style");
    expect(await screen.findByRole("button", { name: skillsChinese.editAction })).toBeTruthy();
  } finally {
    query.clear();
  }
});

it.each([
  { label: "enable->disable", initialDisabled: false, toggledDisabled: true, expectedCheckedState: "unchecked" },
  { label: "disable->enable", initialDisabled: true, toggledDisabled: false, expectedCheckedState: "checked" },
])("M3 ($label): delayed Preview toggle PUT preserves unsaved body draft and submits updated disabled state on Save", async ({
  initialDisabled,
  toggledDisabled,
  expectedCheckedState,
}) => {
  const initialSkill: Skill = {
    id: "reply_style",
    name: "回复风格",
    description: "保持简洁",
    content: "# 原正文",
    source: "user",
    readOnly: false,
    disabled: initialDisabled,
    overridden: false,
    updatedAt: "2026-12-13T08:00:00Z",
  };
  let resolveTogglePut: ((value: unknown) => void) | undefined;
  let currentSkill = initialSkill;
  let putCalls = 0;
  const savedPayloads: unknown[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(currentSkill);
    return reply({ items: [currentSkill], pagination: {} });
  });
  vi.spyOn(client, "PUT").mockImplementation(((_path: string, init?: { body?: Record<string, unknown> }) => {
    putCalls += 1;
    if (putCalls === 1) {
      return new Promise((resolve) => {
        resolveTogglePut = resolve;
      });
    }
    savedPayloads.push(init?.body);
    currentSkill = {
      ...currentSkill,
      ...(init?.body ?? {}),
      updatedAt: "2026-12-13T08:10:00Z",
    };
    return Promise.resolve(reply(currentSkill));
  }) as never);

  const { query } = mountSkillsRouter("/ai/skills/reply_style");
  try {
    const enableSwitch = await screen.findByRole("switch", {
      name: formatMessage(skillsChinese.toggleSkill, { name: "回复风格" }),
    });
    fireEvent.click(enableSwitch);
    await waitFor(() => expect(resolveTogglePut).toBeDefined());

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.editAction }));
    const textarea = (await screen.findByRole("textbox", { name: skillsChinese.content })) as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "# 用户正在输入的未保存正文" } });

    currentSkill = {
      ...initialSkill,
      disabled: toggledDisabled,
      updatedAt: "2026-12-13T08:05:00Z",
    };
    resolveTogglePut!(reply(currentSkill));

    await waitFor(() => expect(query.getQueryData<Skill>(skillKeys.detail("reply_style"))?.updatedAt).toBe("2026-12-13T08:05:00Z"));
    expect((screen.getByRole("textbox", { name: skillsChinese.content }) as HTMLTextAreaElement).value).toBe(
      "# 用户正在输入的未保存正文",
    );

    fireEvent.click(screen.getByRole("button", { name: skillsChinese.save }));
    await waitFor(() => expect(savedPayloads).toHaveLength(1));
    expect(savedPayloads[0]).toEqual({
      name: "回复风格",
      description: "保持简洁",
      content: "# 用户正在输入的未保存正文",
      disabled: toggledDisabled,
    });

    const previewSwitch = await screen.findByRole("switch", {
      name: formatMessage(skillsChinese.toggleSkill, { name: "回复风格" }),
    });
    expect(previewSwitch.getAttribute("data-state")).toBe(expectedCheckedState);
  } finally {
    query.clear();
  }
});
