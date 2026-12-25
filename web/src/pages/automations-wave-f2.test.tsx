// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import AutomationDetailPage from "./automation-detail";
import AutomationEditPage from "./automation-edit";
import AutomationNewPage from "./automation-new";
import AutomationsPage from "./automations";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("min-width") || query.includes("reduce"),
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

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
const page = (items: unknown[]) => ok({ items, pagination: {} });

function makeRule(overrides: Record<string, unknown> = {}) {
  return {
    id: "tsk_1",
    name: "每日洞察",
    action: { kind: "tool", tool: "daily-chat-analyst.push-digest", input: {} },
    senders: { allow: [], deny: [] },
    trigger: "cron",
    cron: "0 9 * * *",
    enabled: true,
    suspended: false,
    permissionMode: "standard",
    sessionRules: [],
    messageFilters: [],
    createdAt: "2026-12-20T00:00:00Z",
    updatedAt: "2026-12-20T00:00:00Z",
    subject: "local_admin",
    scheduleError: "",
    everySeconds: 0,
    events: [],
    ...overrides,
  };
}

function makePluginDetail(overrides: Record<string, unknown> = {}) {
  return {
    name: "daily-chat-analyst",
    title: "每日聊天洞察",
    description: "每日分析群聊",
    version: "0.2.0",
    enabled: true,
    builtin: false,
    approvalRequired: false,
    loadError: "",
    documents: [],
    tools: [],
    skills: [],
    hooks: [],
    automationGroups: [
      {
        bot: {
          id: "bot_insight",
          slug: "insight",
          name: "洞察助手",
          enabled: true,
          suspended: false,
          ownerPlugin: "daily-chat-analyst",
          ownerKey: "insight",
          createdAt: "2026-12-20T00:00:00Z",
          updatedAt: "2026-12-20T00:00:00Z",
        },
        enabledRuleCount: 1,
        totalRuleCount: 1,
        hasScriptRules: false,
        referencingUserRuleCount: 0,
        referencingChatCount: 0,
        rules: [
          {
            id: "tsk_bot_rule",
            name: "群聊日报",
            trigger: "cron",
            cron: "0 9 * * *",
            actionKind: "agent",
            enabled: true,
            suspended: false,
          },
        ],
      },
    ],
    standaloneRules: [],
    ...overrides,
  };
}

function setup(initial = "/automations") {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { id: "u1", username: "admin", admin: true });
  const str = (v: unknown) => (typeof v === "string" && v ? v : undefined);
  const searchSchema = (s: Record<string, unknown>) => ({
    filter: str(s.filter),
    source: str(s.source),
    perm: str(s.perm),
    botID: str(s.botID),
    q: str(s.q),
  });

  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const list = createRoute({ getParentRoute: () => app, path: "/automations", validateSearch: searchSchema, component: AutomationsPage });
  const create = createRoute({
    getParentRoute: () => app,
    path: "/automations/new",
    validateSearch: (s: Record<string, unknown>) => ({ botID: str(s.botID), template: str(s.template) }),
    component: AutomationNewPage,
  });
  const detail = createRoute({ getParentRoute: () => app, path: "/automations/$automationID", validateSearch: searchSchema, component: AutomationDetailPage });
  const edit = createRoute({ getParentRoute: () => app, path: "/automations/$automationID/edit", component: AutomationEditPage });
  const botDetail = createRoute({ getParentRoute: () => app, path: "/bots/$botID", component: () => <div>Bot Detail</div> });
  const pluginDetail = createRoute({
    getParentRoute: () => app,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({ tab: str(s.tab) }),
    component: () => <div>Plugin Detail</div>,
  });
  const runs = createRoute({ getParentRoute: () => app, path: "/runs", component: () => <div>Runs</div> });
  const attention = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div>Attention</div> });
  const outbox = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div>Outbox</div> });
  const bots = createRoute({ getParentRoute: () => app, path: "/bots", component: () => <div>Bots</div> });

  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([list, create, detail, edit, botDetail, pluginDetail, runs, attention, outbox, bots]),
    ]),
    history: createMemoryHistory({ initialEntries: [initial] }),
  });

  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { router, query };
}

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Wave F2 Automations list, detail, and form", () => {
  it("lists tool action badge, filters by plugin/custom source, distinguishes suspended from enabled, and shows 3-state + partial event source hints", async () => {
    const items = [
      makeRule({
        id: "tsk_plugin_susp",
        name: "飞书推送",
        ownerPlugin: "daily-chat-analyst",
        action: { kind: "tool", tool: "daily-chat-analyst.push-digest", input: {} },
        enabled: true,
        suspended: true,
      }),
      makeRule({
        id: "tsk_gap_not_installed",
        name: "晨报就绪后提醒",
        trigger: "event",
        events: ["plugin.morning-brief.ready"],
        action: { kind: "agent", prompt: "整理要点" },
        eventSourceUnavailableReason: "not_installed",
        eventSourceUnavailablePartial: false,
      }),
      makeRule({
        id: "tsk_gap_disabled",
        name: "摘要推送提醒",
        trigger: "event",
        events: ["plugin.daily-chat-analyst.digest_ready"],
        action: { kind: "agent", prompt: "推送提醒" },
        eventSourceUnavailableReason: "disabled",
        eventSourceUnavailablePartial: false,
      }),
      makeRule({
        id: "tsk_gap_not_emitted",
        name: "回复归档",
        trigger: "event",
        events: ["plugin.discord-reply-helper.reply_sent"],
        action: { kind: "script", code: "export default () => ({})" },
        eventSourceUnavailableReason: "not_emitted",
        eventSourceUnavailablePartial: false,
      }),
      makeRule({
        id: "tsk_gap_partial",
        name: "异常或摘要提醒",
        trigger: "event",
        events: ["channel.offline", "plugin.daily-chat-analyst.digest_ready"],
        action: { kind: "agent", prompt: "告警" },
        eventSourceUnavailableReason: "disabled",
        eventSourceUnavailablePartial: true,
      }),
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/automations") return page(items);
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/plugins") return ok({ items: [] });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return page([]);
    }) as never);

    setup("/automations");

    const suspRow = (await screen.findByText("飞书推送")).closest("[data-automation-row]") as HTMLElement;
    expect(within(suspRow).getByText("工具")).toBeTruthy();
    expect(within(suspRow).getByText("已挂起")).toBeTruthy();
    const suspSwitch = within(suspRow).getByRole("switch") as HTMLButtonElement;
    expect(suspSwitch.getAttribute("aria-checked")).toBe("true");
    expect(suspSwitch.disabled).toBe(true);

    expect(within(screen.getByText("晨报就绪后提醒").closest("[data-automation-row]")!).getByText("来源插件未安装")).toBeTruthy();
    expect(within(screen.getByText("摘要推送提醒").closest("[data-automation-row]")!).getByText("来源插件未启用")).toBeTruthy();
    expect(within(screen.getByText("回复归档").closest("[data-automation-row]")!).getByText("来源插件不再发布此事件")).toBeTruthy();
    expect(within(screen.getByText("异常或摘要提醒").closest("[data-automation-row]")!).getByText("部分事件来源不可用")).toBeTruthy();

    const pluginFilterBtn = screen.getByRole("button", { name: /^来自插件/ });
    fireEvent.click(pluginFilterBtn);
    await waitFor(() => expect(screen.queryByText("晨报就绪后提醒")).toBeNull());
    expect(screen.getByText("飞书推送")).toBeTruthy();

    const customFilterBtn = screen.getByRole("button", { name: /^自定义/ });
    fireEvent.click(customFilterBtn);
    await waitFor(() => expect(screen.queryByText("飞书推送")).toBeNull());
    expect(screen.getByText("晨报就绪后提醒")).toBeTruthy();
  });

  it("renders plugin script 12-line numbered preview, expands/collapses, opens PluginSourceDialog, and guides script rule copy to whole-plugin fork", async () => {
    const scriptBody = Array.from({ length: 18 }, (_, i) => `const line${i + 1} = ${i + 1};`).join("\n");
    const task = makeRule({
      id: "tsk_script",
      name: "清理旧指标",
      ownerPlugin: "daily-chat-analyst",
      trigger: "cron",
      cron: "0 3 * * 0",
      action: { kind: "script", scriptPath: "scripts/clean.ts" },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: { path?: string } } }) => {
      if (path === "/api/v1/automations") return page([task]);
      if (path === "/api/v1/automations/{automationID}") return ok(task);
      if (path === "/api/v1/plugins/{name}") return ok(makePluginDetail());
      if (path === "/api/v1/plugins/{name}/files") {
        const reqPath = init?.params?.query?.path;
        if (reqPath === "scripts/clean.ts") {
          return ok({ path: "scripts/clean.ts", content: scriptBody, size: scriptBody.length, previewable: true });
        }
        return ok({ files: [{ path: "plugin.json", size: 120, previewable: true }, { path: "scripts/clean.ts", size: scriptBody.length, previewable: true }] });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return page([]);
    }) as never);

    setup("/automations/tsk_script");

    expect(await screen.findByText("scripts/clean.ts")).toBeTruthy();
    const codeRegion = screen.getByRole("region", { name: "scripts/clean.ts" });
    expect(codeRegion.textContent).toContain("const line12 = 12;");
    expect(codeRegion.textContent).not.toContain("const line13 = 13;");

    const expandBtn = screen.getByRole("button", { name: "展开全部（共 18 行）" });
    fireEvent.click(expandBtn);
    expect(codeRegion.textContent).toContain("const line18 = 18;");
    fireEvent.click(screen.getByRole("button", { name: "收起" }));
    expect(codeRegion.textContent).not.toContain("const line18 = 18;");

    fireEvent.click(screen.getByRole("button", { name: "查看完整文件" }));
    const sourceDialog = await screen.findByRole("dialog", { name: "每日聊天洞察" });
    expect(within(sourceDialog).getByText("只读")).toBeTruthy();
    expect(within(sourceDialog).getByText("scripts/clean.ts")).toBeTruthy();
    fireEvent.click(within(sourceDialog).getByRole("button", { name: "关闭" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    const header = screen.getByRole("region", { name: "页头" });
    fireEvent.click(within(header).getByRole("button", { name: "复制" }));
    const forkGuideDialog = await screen.findByRole("dialog", { name: "复制「清理旧指标」需要复刻整个插件" });
    expect(within(forkGuideDialog).getByRole("button", { name: "复刻整个插件" })).toBeTruthy();
  });

  it("detaches standalone plugin agent rule with personal-permission notice and disables copy when plugin is disabled", async () => {
    const task = makeRule({
      id: "tsk_agent",
      name: "月度复盘",
      ownerPlugin: "daily-chat-analyst",
      action: { kind: "agent", prompt: "汇总月报" },
    });
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
      ok({
        automation: { ...task, id: "tsk_agent_copy", name: "月度复盘 副本", ownerPlugin: "" },
        permissionMode: "standard",
      }) as never,
    );
    const toastSpy = vi.spyOn(toast, "success");

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/automations") return page([task]);
      if (path === "/api/v1/automations/{automationID}") return ok(task);
      if (path === "/api/v1/plugins/{name}") return ok(makePluginDetail());
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return page([]);
    }) as never);

    setup("/automations/tsk_agent");

    const copyBtn = (await screen.findByRole("button", { name: "复制" })) as HTMLButtonElement;
    await waitFor(() => expect(copyBtn.disabled).toBe(false));
    fireEvent.click(copyBtn);

    const dialog = await screen.findByRole("dialog", { name: "复制「月度复盘」？" });
    expect(dialog.textContent).toContain("副本将以你的个人权限运行。");
    fireEvent.click(within(dialog).getByRole("button", { name: "复制" }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/automations/{automationID}/detach", {
        params: { path: { automationID: "tsk_agent" } },
      });
    });
    expect(toastSpy).toHaveBeenCalledWith("已复制，插件原版已停用", expect.anything());
  });

  it("guides bot-bound plugin rule copy to Bot group detach and disables copy when plugin is disabled", async () => {
    const botRule = makeRule({
      id: "tsk_bot_rule",
      name: "群聊日报",
      ownerPlugin: "daily-chat-analyst",
      botID: "bot_insight",
      action: { kind: "agent", prompt: "汇总群聊" },
    });
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
      ok({
        bot: { id: "bot_copy_1", name: "洞察助手 副本", slug: "insight-copy", enabled: true },
        automations: [],
        hasAgentRules: true,
        referencingUserRuleCount: 0,
        referencingChatCount: 0,
      }) as never,
    );

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/automations") return page([botRule]);
      if (path === "/api/v1/automations/{automationID}") return ok(botRule);
      if (path === "/api/v1/plugins/{name}") return ok(makePluginDetail());
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return page([]);
    }) as never);

    setup("/automations/tsk_bot_rule");

    const copyGroupBtn = (await screen.findByRole("button", { name: "复制整组" })) as HTMLButtonElement;
    await waitFor(() => expect(copyGroupBtn.disabled).toBe(false));
    fireEvent.click(copyGroupBtn);
    const dialog = await screen.findByRole("dialog", { name: "复制「洞察助手」？" });
    fireEvent.click(within(dialog).getByRole("button", { name: "复制" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/bots/{botID}/detach", {
        params: { path: { botID: "bot_insight" } },
      });
    });

    cleanup();
    vi.restoreAllMocks();
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/automations") return page([{ ...botRule, suspended: true }]);
      if (path === "/api/v1/automations/{automationID}") return ok({ ...botRule, suspended: true });
      if (path === "/api/v1/plugins/{name}") return ok(makePluginDetail({ enabled: false }));
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return page([]);
    }) as never);

    setup("/automations/tsk_bot_rule");
    const disabledCopyBtn = (await screen.findByRole("button", { name: "复制整组" })) as HTMLButtonElement;
    await waitFor(() => expect(disabledCopyBtn.disabled).toBe(true));
    expect(disabledCopyBtn.title).toBe("插件已停用");
  });

  it("uses Tool naming (never Function) and supports multi-selecting plugin and channel events in AutomationNewPage", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
      ok(makeRule({ id: "tsk_created", name: "多事件规则", trigger: "event", events: ["plugin.daily-chat-analyst.digest_ready", "channel.offline"] })) as never,
    );

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            {
              name: "daily-chat-analyst",
              title: "每日聊天洞察",
              description: "洞察",
              enabled: true,
              builtin: false,
              permissions: ["events.write"],
              documents: [],
              tools: [{ name: "daily-chat-analyst.push-digest", description: "推送摘要", inputSchema: { type: "object" } }],
            },
          ],
        });
      }
      if (path === "/api/v1/plugins/{name}/runtime") {
        return ok({
          name: "daily-chat-analyst",
          events: [{ type: "plugin.daily-chat-analyst.digest_ready", sequence: 1, depth: 1, time: "2026-12-24T09:00:00Z", data: {} }],
          http: [],
          kv: [],
        });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/channels") return ok({ items: [] });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return page([]);
    }) as never);

    setup("/automations/new");

    expect(await screen.findByRole("radio", { name: "提示词" })).toBeTruthy();
    expect(screen.getByRole("radio", { name: "脚本" })).toBeTruthy();
    expect(screen.getByRole("radio", { name: "工具" })).toBeTruthy();
    expect(screen.queryByText(/函数/)).toBeNull();

    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "多事件规则" } });
    fireEvent.click(screen.getByRole("radio", { name: /事件/ }));

    const pluginEventCard = await screen.findByRole("checkbox", { name: /plugin\.daily-chat-analyst\.digest_ready/ });
    const channelEventCard = screen.getByRole("checkbox", { name: /channel\.offline/ });
    fireEvent.click(pluginEventCard);
    fireEvent.click(channelEventCard);

    expect(pluginEventCard.getAttribute("aria-checked")).toBe("true");
    expect(channelEventCard.getAttribute("aria-checked")).toBe("true");

    fireEvent.click(screen.getByRole("radio", { name: "工具" }));
    const toolSelect = await screen.findByLabelText(/已安装工具|工具/);
    fireEvent.change(toolSelect, { target: { value: "daily-chat-analyst.push-digest" } });

    fireEvent.click(screen.getByRole("button", { name: /创建规则/ }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/automations",
        expect.objectContaining({
          body: expect.objectContaining({
            name: "多事件规则",
            trigger: "event",
            events: ["plugin.daily-chat-analyst.digest_ready", "channel.offline"],
          }),
        }),
      );
    });
  });
});
