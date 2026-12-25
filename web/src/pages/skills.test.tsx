// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client, type Skill } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { operationsControlsEnglish } from "@/locales/operations-controls";
import { formatMessage } from "@/locales/format-message";
import { skillsChinese, skillsEnglish } from "@/locales/skills";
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
];

it("opens the skill editor in English", async () => {
  chooseLocale("en");
  vi.spyOn(client, "GET").mockResolvedValue(reply({ items: [], pagination: {} }));
  const query = new QueryClient();
  const { container } = render(<QueryClientProvider client={query}><SkillsPage /></QueryClientProvider>);
  try {
    expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
    expect(container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
    fireEvent.click(await screen.findByRole("button", { name: skillsEnglish.createSkill }));
    const dialog = within(screen.getByRole("dialog", { name: skillsEnglish.createSkill }));
    expect(dialog.getByRole("textbox", { name: skillsEnglish.content })).toBeTruthy();
  } finally { query.clear(); }
});

it("previews Markdown headings and content after entering a new skill body", async () => {
  vi.spyOn(client, "GET").mockResolvedValue(reply({ items: [], pagination: {} }));
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><SkillsPage /></QueryClientProvider>);
  try {
    fireEvent.click(await screen.findByRole("button", { name: skillsChinese.createSkill }));
    const dialog = within(await screen.findByRole("dialog", { name: skillsChinese.createSkill }));
    fireEvent.change(dialog.getByRole("textbox", { name: skillsChinese.content }), { target: { value: "## 步骤\n\n1. 回复要简短" } });
    fireEvent.mouseDown(dialog.getByRole("tab", { name: skillsChinese.preview }));
    expect(await dialog.findByRole("heading", { name: "步骤", level: 2 })).toBeTruthy();
    expect(dialog.getByRole("listitem").textContent).toBe("回复要简短");
  } finally {
    query.clear();
  }
});

it("filters skills by source and renders source, overridden, and timestamp states", async () => {
  chooseLocale("en");
  vi.spyOn(client, "GET").mockResolvedValue(reply({ items: sampleSkills, pagination: {} }));
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><SkillsPage /></QueryClientProvider>);
  try {
    expect(await screen.findByText("Analyze Summary")).toBeTruthy();
    expect(screen.getByText("Clean Builtin")).toBeTruthy();
    expect(screen.getByText("Agent Learned")).toBeTruthy();
    expect(screen.getByText("Reply Style")).toBeTruthy();

    const cleanRow = screen.getByText("Clean Builtin").closest("tr")!;
    expect(cleanRow.textContent).toContain("—");
    expect(within(cleanRow).getByText("Built-in")).toBeTruthy();

    const overriddenRow = screen.getByText("Analyze Summary").closest("tr")!;
    expect(within(overriddenRow).getByText("Built-in")).toBeTruthy();
    expect(within(overriddenRow).getByText("Customized")).toBeTruthy();

    const agentRow = screen.getByText("Agent Learned").closest("tr")!;
    expect(within(agentRow).getByText("Agent")).toBeTruthy();

    const userRow = screen.getByText("Reply Style").closest("tr")!;
    expect(within(userRow).getByText("Custom")).toBeTruthy();

    const filterGroup = screen.getByRole("group");
    fireEvent.click(within(filterGroup).getByRole("button", { name: /^Built-in/ }));
    expect(screen.getByText("Analyze Summary")).toBeTruthy();
    expect(screen.getByText("Clean Builtin")).toBeTruthy();
    expect(screen.queryByText("Agent Learned")).toBeNull();
    expect(screen.queryByText("Reply Style")).toBeNull();

    fireEvent.click(within(filterGroup).getByRole("button", { name: /^Agent/ }));
    expect(screen.getByText("Agent Learned")).toBeTruthy();
    expect(screen.queryByText("Analyze Summary")).toBeNull();

    fireEvent.click(within(filterGroup).getByRole("button", { name: /^Custom/ }));
    expect(screen.getByText("Reply Style")).toBeTruthy();
    expect(screen.queryByText("Agent Learned")).toBeNull();

    fireEvent.click(within(filterGroup).getByRole("button", { name: /^All/ }));
    expect(screen.getByText("Analyze Summary")).toBeTruthy();
    expect(screen.getByText("Reply Style")).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("filters plugin and channel skills, shows origin and offline badges, toggles switch, and opens read-only preview", async () => {
  chooseLocale("en");
  const pluginSkill = sampleSkills.find((s) => s.source === "plugin")!;
  const channelSkill = sampleSkills.find((s) => s.source === "channel")!;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/skills/{id}") return reply(pluginSkill);
    return reply({ items: sampleSkills, pagination: {} });
  });
  const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(reply({ ...pluginSkill, disabled: true }));
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><SkillsPage /></QueryClientProvider>);
  try {
    const pluginRow = (await screen.findByText("Plugin Triage")).closest("tr")!;
    expect(within(pluginRow).getByText("Plugin · acme")).toBeTruthy();

    const channelRow = screen.getByText("Channel Reply").closest("tr")!;
    expect(within(channelRow).getByText("Channel · Discord Work")).toBeTruthy();
    expect(within(channelRow).getByText("Offline")).toBeTruthy();

    const filterGroup = screen.getByRole("group");
    fireEvent.click(within(filterGroup).getByRole("button", { name: /^Plugins/ }));
    expect(screen.getByText("Plugin Triage")).toBeTruthy();
    expect(screen.queryByText("Channel Reply")).toBeNull();
    expect(screen.queryByText("Reply Style")).toBeNull();

    fireEvent.click(within(filterGroup).getByRole("button", { name: /^Channels/ }));
    expect(screen.getByText("Channel Reply")).toBeTruthy();
    expect(screen.queryByText("Plugin Triage")).toBeNull();

    fireEvent.click(within(filterGroup).getByRole("button", { name: /^All/ }));

    const pluginSwitch = within(screen.getByText("Plugin Triage").closest("tr")!).getByRole("switch");
    fireEvent.click(pluginSwitch);
    await vi.waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith("/api/v1/skills/{id}", {
        params: { path: { id: "acme.triage" } },
        body: { disabled: true },
      });
    });

    const pluginMenuBtn = screen.getByRole("button", { name: formatMessage(operationsControlsEnglish.actionsFor, { name: "Plugin Triage" }) });
    fireEvent.pointerDown(pluginMenuBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(screen.queryByRole("menuitem", { name: skillsEnglish.deleteAction })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: /Reset to default/ })).toBeNull();
    const viewItem = await screen.findByRole("menuitem", { name: "View" });
    fireEvent.click(viewItem);

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("Plugin · acme")).toBeTruthy();
    const rawTab = await within(dialog).findByRole("tab", { name: "Raw" });
    expect(within(dialog).queryByRole("button", { name: skillsEnglish.save })).toBeNull();
    expect(within(dialog).queryByRole("button", { name: skillsEnglish.delete })).toBeNull();
    expect(within(dialog).getAllByRole("button", { name: "Close" }).length).toBeGreaterThanOrEqual(1);
    fireEvent.mouseDown(rawTab);
    expect(within(dialog).getByText(/Check priority\./)).toBeTruthy();
    expect(channelSkill.offline).toBe(true);
  } finally {
    query.clear();
  }
});

it("toggles skill disabled state via switch with PUT /api/v1/skills/{id}", async () => {
  chooseLocale("en");
  vi.spyOn(client, "GET").mockResolvedValue(reply({ items: sampleSkills, pagination: {} }));
  const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(reply({ ...sampleSkills[0], disabled: true }));
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><SkillsPage /></QueryClientProvider>);
  try {
    const enabledRow = (await screen.findByText("Analyze Summary")).closest("tr")!;
    const enabledSwitch = within(enabledRow).getByRole("switch");
    expect(enabledSwitch.getAttribute("data-state")).toBe("checked");
    fireEvent.click(enabledSwitch);
    await vi.waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith("/api/v1/skills/{id}", {
        params: { path: { id: "analyze-summary" } },
        body: { disabled: true },
      });
    });

    const disabledRow = screen.getByText("Clean Builtin").closest("tr")!;
    const disabledSwitch = within(disabledRow).getByRole("switch");
    expect(disabledSwitch.getAttribute("data-state")).toBe("unchecked");
    fireEvent.click(disabledSwitch);
    await vi.waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith("/api/v1/skills/{id}", {
        params: { path: { id: "builtin-clean" } },
        body: { disabled: false },
      });
    });
  } finally {
    query.clear();
  }
});

it("hides delete on builtin rows and resets overridden builtin via row menu and dialog", async () => {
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
    return reply({ items: sampleSkills, pagination: {} });
  });
  const postSpy = vi.spyOn(client, "POST").mockImplementation(async () => {
    detailSkill = resetResp;
    return reply(resetResp);
  });
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><SkillsPage /></QueryClientProvider>);
  try {
    await screen.findByText("Analyze Summary");

    const builtinMenuBtn = screen.getByRole("button", { name: formatMessage(operationsControlsEnglish.actionsFor, { name: "Analyze Summary" }) });
    fireEvent.pointerDown(builtinMenuBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(screen.queryByRole("menuitem", { name: skillsEnglish.deleteAction })).toBeNull();
    const resetMenuItem = await screen.findByRole("menuitem", { name: /Reset to default/ });
    fireEvent.click(resetMenuItem);

    const alertDialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(alertDialog).getByRole("button", { name: /^Reset/ }));
    await vi.waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/skills/{id}/reset", {
        params: { path: { id: "analyze-summary" } },
      });
    });
    await vi.waitFor(() => {
      expect(screen.queryByRole("alertdialog")).toBeNull();
    });

    detailSkill = sampleSkills[0];
    postSpy.mockClear();
    fireEvent.click(screen.getByRole("button", { name: formatMessage(skillsEnglish.editRow, { name: "Analyze Summary" }) }));
    const editDialog = await screen.findByRole("dialog");
    expect(within(editDialog).getByText("Built-in")).toBeTruthy();
    expect(within(editDialog).getByText("Customized")).toBeTruthy();
    const resetBtn = await within(editDialog).findByRole("button", { name: "Reset to default" });
    fireEvent.click(resetBtn);
    await vi.waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/skills/{id}/reset", {
        params: { path: { id: "analyze-summary" } },
      });
    });
    await vi.waitFor(() => {
      expect((within(editDialog).getByRole("textbox", { name: skillsEnglish.content }) as HTMLTextAreaElement).value).toBe("# Restored default body");
    });
  } finally {
    query.clear();
  }
});

it("detaches a plugin skill via shared confirm dialog with reference count warning and opens detached skill editor from toast action", async () => {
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

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const skillsRoute = createRoute({ getParentRoute: () => root, path: "/settings/skills", component: SkillsPage });
  const pluginRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({ tab: typeof s.tab === "string" ? s.tab : undefined }),
    component: () => <div>Plugin Skills Tab</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([skillsRoute, pluginRoute]),
    history: createMemoryHistory({ initialEntries: ["/settings/skills"] }),
  });

  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  try {
    expect(await screen.findByText("每日摘要")).toBeTruthy();
    expect(screen.getByText("/daily-chat-analyst.daily-brief")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "查看 每日摘要" }));
    const previewDialog = await screen.findByRole("dialog");
    expect(await within(previewDialog).findByText("/daily-chat-analyst.daily-brief")).toBeTruthy();

    fireEvent.click(within(previewDialog).getByRole("button", { name: "复制" }));
    const confirmDialog = await screen.findByRole("dialog", { name: "复制「每日摘要」？" });
    expect(confirmDialog.textContent).toContain("将创建你的独立副本并停用插件原版，避免 Agent 看到重复技能。");
    expect(confirmDialog.textContent).toContain("同插件内有 2 个启用中的 Bot 或规则正在引用原技能。");

    fireEvent.click(within(confirmDialog).getByRole("button", { name: "复制" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/skills/{id}/detach", {
        params: { path: { id: "daily-chat-analyst.daily-brief" } },
      });
    });

    const detachToastCall = toastSpy.mock.calls.find(([msg]) => msg === "已复制，插件原版已停用");
    expect(detachToastCall).toBeTruthy();
    const toastAction = (detachToastCall?.[1] as { action?: { label: string; onClick: () => void } } | undefined)?.action;
    expect(toastAction?.label).toBe("编辑");
    toastAction?.onClick();

    const editDialog = await screen.findByRole("dialog", { name: /编辑技能 daily_brief_copy/ });
    expect(editDialog).toBeTruthy();
    fireEvent.click(await within(editDialog).findByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: /插件 · daily-chat-analyst/ }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/installed/daily-chat-analyst");
      expect((router.state.location.search as { tab?: string }).tab).toBe("skills");
    });
  } finally {
    query.clear();
  }
});
