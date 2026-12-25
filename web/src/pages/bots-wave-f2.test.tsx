// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { TooltipProvider } from "@/components/ui/menu";
import { client } from "@/lib/api";
import { events } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import BotDetailPage from "./bot-detail";
import BotsPage from "./bots";
import OutboxPage from "./outbox";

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

const pluginBot = {
  id: "bot_plugin_insight",
  slug: "daily-chat-analyst-insight",
  name: "洞察助手",
  description: "整理每日群聊洞察",
  enabled: true,
  suspended: false,
  model: "",
  ownerPlugin: "daily-chat-analyst",
  ownerKey: "insight",
  soul: "# 洞察助手\n\n每天汇总重点结论。",
  soulPath: "",
  automationCount: 2,
  createdAt: "2026-12-20T00:00:00Z",
  updatedAt: "2026-12-20T00:00:00Z",
};

const suspendedPluginBot = {
  ...pluginBot,
  id: "bot_plugin_susp",
  slug: "daily-chat-analyst-risk",
  name: "风险巡检",
  suspended: true,
  enabled: true,
  ownerKey: "risk",
};

const pluginDetailFixture = {
  name: "daily-chat-analyst",
  title: "每日聊天洞察",
  description: "洞察插件",
  version: "0.2.0",
  enabled: true,
  builtin: false,
  approvalRequired: false,
  loadError: "",
  documents: [],
  tools: [],
  skills: [],
  hooks: [],
  standaloneRules: [],
  automationGroups: [
    {
      bot: pluginBot,
      enabledRuleCount: 2,
      totalRuleCount: 2,
      hasScriptRules: false,
      referencingUserRuleCount: 1,
      referencingChatCount: 2,
      rules: [
        { id: "tsk_r1", name: "每日简报", trigger: "cron", cron: "0 9 * * *", actionKind: "agent", enabled: true, suspended: false },
        { id: "tsk_r2", name: "推送飞书", trigger: "event", events: ["plugin.daily-chat-analyst.digest_ready"], actionKind: "tool", enabled: true, suspended: false },
      ],
    },
  ],
};

function setup(initial = "/bots") {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { id: "u1", username: "admin", admin: true });

  function Shell() {
    const [host, setHost] = useState<HTMLDivElement | null>(null);
    return (
      <DialogPrimitive.Root>
        <HeaderLocation.Provider value={host}>
          <div className="flex h-[900px] w-[1440px] flex-col">
            <PageHeaderFrame setHost={setHost} />
            <div className="flex min-h-0 flex-1 flex-col">
              <Outlet />
            </div>
          </div>
        </HeaderLocation.Provider>
      </DialogPrimitive.Root>
    );
  }

  const str = (v: unknown) => (typeof v === "string" && v ? v : undefined);
  const botsSearch = (s: Record<string, unknown>) => ({ filter: str(s.filter), q: str(s.q) });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: Shell });
  const botsRoute = createRoute({ getParentRoute: () => app, path: "/bots", validateSearch: botsSearch, component: BotsPage });
  const botNewRoute = createRoute({ getParentRoute: () => app, path: "/bots/new", component: () => <div>Bot New</div> });
  const botDetailRoute = createRoute({ getParentRoute: () => app, path: "/bots/$botID", validateSearch: botsSearch, component: BotDetailPage });
  const pluginDetailRoute = createRoute({
    getParentRoute: () => app,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({ tab: str(s.tab) }),
    component: () => <div>Plugin Detail</div>,
  });
  const outboxRoute = createRoute({
    getParentRoute: () => app,
    path: "/outbox",
    validateSearch: (s: Record<string, unknown>) => ({
      status: str(s.status),
      channelID: str(s.channelID),
      botID: str(s.botID),
      authorKind: str(s.authorKind),
      requested: s.requested === "send" || s.requested === "draft" ? s.requested : undefined,
      q: str(s.q),
    }),
    component: OutboxPage,
  });
  const outboxNewRoute = createRoute({ getParentRoute: () => app, path: "/outbox/new", component: () => <div>Outbox New</div> });
  const outboxDetailRoute = createRoute({ getParentRoute: () => app, path: "/outbox/$outboxID", component: () => <div>Outbox Detail</div> });
  const assistantRoute = createRoute({ getParentRoute: () => app, path: "/assistant", component: () => <div>Assistant</div> });
  const automationsRoute = createRoute({ getParentRoute: () => app, path: "/automations", component: () => <div>Automations</div> });
  const automationNewRoute = createRoute({ getParentRoute: () => app, path: "/automations/new", component: () => <div>Automation New</div> });
  const automationDetailRoute = createRoute({ getParentRoute: () => app, path: "/automations/$automationID", component: () => <div>Automation Detail</div> });
  const runsRoute = createRoute({ getParentRoute: () => app, path: "/runs", component: () => <div>Runs</div> });
  const runDetailRoute = createRoute({ getParentRoute: () => app, path: "/runs/$runID", component: () => <div>Run Detail</div> });
  const attentionRoute = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div>Attention</div> });
  const workspaceRoute = createRoute({ getParentRoute: () => app, path: "/workspace", component: () => <div>Workspace</div> });

  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([
        botsRoute,
        botNewRoute,
        botDetailRoute,
        pluginDetailRoute,
        outboxRoute,
        outboxNewRoute,
        outboxDetailRoute,
        assistantRoute,
        automationsRoute,
        automationNewRoute,
        automationDetailRoute,
        runsRoute,
        runDetailRoute,
        attentionRoute,
        workspaceRoute,
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [initial] }),
  });

  render(
    <QueryClientProvider client={query}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return { router, query };
}

beforeEach(() => {
  chooseLocale("zh-Hans");
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Wave F2 Bots & Outbox plugin integration", () => {
  it("shows plugin source badge, suspended state, and shared impact disable dialog on Bots list", async () => {
    const disableSpy = vi.fn().mockResolvedValue(ok({ bot: { ...pluginBot, enabled: false } }));
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") return ok({ items: [pluginBot, suspendedPluginBot] });
      if (path === "/api/v1/plugins/{name}") return ok(pluginDetailFixture);
      if (path === "/api/v1/models") return ok({ items: [{ info: { id: "claude-sonnet", name: "Claude Sonnet" } }] });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation(disableSpy as never);

    setup("/bots");

    const activeRow = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-bot-row="bot_plugin_insight"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(activeRow).getByText("daily-chat-analyst")).toBeTruthy();

    const suspRow = document.querySelector<HTMLElement>('[data-bot-row="bot_plugin_susp"]')!;
    expect(within(suspRow).getByText("已挂起")).toBeTruthy();
    const suspSwitch = within(suspRow).getByRole("switch") as HTMLButtonElement;
    expect(suspSwitch.disabled).toBe(true);
    expect(suspSwitch.getAttribute("aria-checked")).toBe("true");

    fireEvent.click(within(activeRow).getByRole("switch", { name: "停用 洞察助手" }));
    const impactDialog = await screen.findByRole("dialog", { name: "停用「洞察助手」？" });
    expect(impactDialog.textContent).toContain("你的 1 条绑定规则会随之停用");
    expect(impactDialog.textContent).toContain("使用它的 2 个对话会随之停用");
    fireEvent.click(within(impactDialog).getByRole("button", { name: "停用" }));
    await waitFor(() => {
      expect(disableSpy).toHaveBeenCalledWith("/api/v1/bots/{botID}/disable", {
        params: { path: { botID: "bot_plugin_insight" } },
      });
    });
  });

  it("renders read-only SOUL, independent model override, and shared group detach dialog on plugin Bot detail", async () => {
    const patchSpy = vi.fn().mockResolvedValue(ok({ ...pluginBot, model: "claude-sonnet" }));
    const postSpy = vi.fn().mockResolvedValue(
      ok({
        bot: { ...pluginBot, id: "bot_copy", name: "洞察助手 副本", ownerPlugin: "" },
        automations: [],
        hasAgentRules: true,
        referencingUserRuleCount: 1,
        referencingChatCount: 2,
      }),
    );
    const toastSpy = vi.spyOn(toast, "success");

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") return ok({ items: [pluginBot] });
      if (path === "/api/v1/bots/{botID}") return ok(pluginBot);
      if (path === "/api/v1/plugins/{name}") return ok(pluginDetailFixture);
      if (path === "/api/v1/models") return ok({ items: [{ info: { id: "claude-sonnet", name: "Claude Sonnet" } }] });
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "PATCH").mockImplementation(patchSpy as never);
    vi.spyOn(client, "POST").mockImplementation(postSpy as never);

    setup("/bots/bot_plugin_insight");

    expect(await screen.findByText("daily-chat-analyst")).toBeTruthy();
    const soulSection = screen.getByRole("region", { name: "SOUL" });
    expect(within(soulSection).queryByRole("button", { name: "编辑" })).toBeNull();
    expect(within(soulSection).queryByRole("button", { name: "创建" })).toBeNull();
    expect(soulSection.textContent).toContain("每天汇总重点结论");

    const modelSelect = await screen.findByRole("combobox", { name: "洞察助手 的模型" });
    expect(modelSelect.textContent).toContain("跟随系统默认模型");
    fireEvent.click(modelSelect);
    fireEvent.click(await screen.findByRole("option", { name: /Claude Sonnet/ }));
    await waitFor(() => {
      expect(patchSpy).toHaveBeenCalledWith("/api/v1/bots/{botID}", {
        params: { path: { botID: "bot_plugin_insight" } },
        body: { model: "claude-sonnet" },
      });
    });

    const header = screen.getByRole("region", { name: "页头" });
    fireEvent.click(within(header).getByRole("button", { name: "复制" }));
    const detachDialog = await screen.findByRole("dialog", { name: "复制「洞察助手」？" });
    expect(detachDialog.textContent).toContain("将复制此 Bot 及其 2 条关联规则为你的独立副本，并停用插件原版。");
    expect(detachDialog.textContent).toContain("副本将以你的个人权限运行。");
    fireEvent.click(within(detachDialog).getByRole("button", { name: "复制" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/api/v1/bots/{botID}/detach", {
        params: { path: { botID: "bot_plugin_insight" } },
      });
    });
    expect(toastSpy).toHaveBeenCalledWith("已复制，插件原版已停用", expect.anything());
  });

  it("displays plugin attribution for plugin-bot outbox drafts without regression", async () => {
    const draft = {
      id: "ob_plugin_1",
      name: "日报提醒草稿",
      status: "draft",
      requested: "draft",
      holdReason: "policy_draft",
      authorKind: "run",
      botID: pluginBot.id,
      botName: pluginBot.name,
      revision: 1,
      totalCount: 1,
      doneCount: 0,
      failedCount: 0,
      canceledCount: 0,
      contentPreview: "这是来自插件 Bot 的草稿",
      createdAt: "2026-12-20T06:00:00Z",
      updatedAt: "2026-12-20T06:05:00Z",
      targets: [
        { position: 0, channelID: "ch_dc", channelName: "Discord", channelType: "discord", channelOnline: true, sessionID: "s1", sessionName: "林远", status: "pending" },
      ],
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/bots") return ok({ items: [pluginBot] });
      if (path === "/api/v1/channels") return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 1, outbox: 1, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/outbox") {
        const q = init?.params?.query ?? {};
        if (q.status === "draft") return ok({ items: [draft], total: 1, pagination: {} });
        return ok({ items: [], total: 0, pagination: {} });
      }
      return ok({ items: [], total: 0, pagination: {} });
    }) as never);

    setup("/outbox");

    const row = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-outbox-row="ob_plugin_1"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(row.textContent).toContain("洞察助手");
    expect(row.textContent).toContain("daily-chat-analyst");
  });
});
