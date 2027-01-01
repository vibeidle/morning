// @vitest-environment jsdom
import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { isValidElement, useState } from "react";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame } from "@/components/layout/page";
import { ApiError, client } from "@/lib/api";
import { defaultBotAvatarPreset } from "@/lib/bot-avatar";
import { events, type CloudEvent } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import AutomationDetailPage from "./automation-detail";
import AutomationNewPage from "./automation-new";
import AutomationsPage from "./automations";
import BotDetailPage from "./bot-detail";
import BotNewPage from "./bot-new";
import BotsPage from "./bots";
import { appendPromptEditorText, setPromptEditorText } from "@/test/prompt-editor";

vi.hoisted(() => {
  window.scrollTo = () => {};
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

function toastTexts(spy: { mock: { calls: unknown[][] } }): string[] {
  return spy.mock.calls.map(([arg]) =>
    typeof arg === "string"
      ? arg
      : isValidElement<{ describe?: () => string }>(arg) && typeof arg.props.describe === "function"
        ? arg.props.describe()
        : String(arg),
  );
}

const bot1 = {
  id: "bot_01cs",
  slug: "customer-support",
  name: "客户支持",
  description: "跟进重点客户交付承诺",
  avatar: "emerald",
  enabled: true,
  model: "",
  soulPath: "/bots/customer-support/SOUL",
  automationCount: 3,
  createdAt: "2026-12-17T00:00:00Z",
  updatedAt: "2026-12-17T00:00:00Z",
};

const bot2 = {
  id: "bot_02watch",
  slug: "alert-monitor",
  name: "告警监测",
  description: "监测渠道异常并汇总",
  avatar: "amber",
  enabled: false,
  model: "",
  soulPath: "/bots/alert-monitor/SOUL",
  automationCount: 0,
  createdAt: "2026-12-17T00:00:00Z",
  updatedAt: "2026-12-17T00:00:00Z",
};

function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

function renderBotsApp(initial = "/bots") {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { id: "u1", username: "admin", admin: true });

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

  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app", component: Shell });
  const botsSearch = (s: Record<string, unknown>) => ({
    filter: str(s.filter),
    q: str(s.q),
  });
  const botsRoute = createRoute({ getParentRoute: () => app, path: "/bots", validateSearch: botsSearch, component: BotsPage });
  const botNewRoute = createRoute({ getParentRoute: () => app, path: "/bots/new", component: BotNewPage });
  const botDetailRoute = createRoute({ getParentRoute: () => app, path: "/bots/$botID", validateSearch: botsSearch, component: BotDetailPage });
  const assistantRoute = createRoute({
    getParentRoute: () => app,
    path: "/assistant",
    validateSearch: (s: Record<string, unknown>) => ({ botID: str(s.botID) }),
    component: () => <div data-assistant-placeholder="">Assistant</div>,
  });
  const assistantSessionRoute = createRoute({ getParentRoute: () => app, path: "/assistant/$sessionID", component: () => <div /> });
  const automationsSearch = (s: Record<string, unknown>) => ({
    filter: str(s.filter),
    botID: str(s.botID),
    permissionMode: str(s.permissionMode),
    q: str(s.q),
  });
  const automationsRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations",
    validateSearch: automationsSearch,
    component: AutomationsPage,
  });
  const automationNewRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations/new",
    validateSearch: (s: Record<string, unknown>) => ({
      botID: str(s.botID),
      preset: str(s.preset),
      channelID: str(s.channelID),
      sessionID: str(s.sessionID),
    }),
    component: AutomationNewPage,
  });
  const automationDetailRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations/$automationID",
    validateSearch: automationsSearch,
    component: AutomationDetailPage,
  });
  const automationEditRoute = createRoute({
    getParentRoute: () => app,
    path: "/automations/$automationID/edit",
    component: () => <div />,
  });
  const runsRoute = createRoute({ getParentRoute: () => app, path: "/runs", component: () => <div /> });
  const runDetailRoute = createRoute({ getParentRoute: () => app, path: "/runs/$runID", component: () => <div /> });
  const attentionRoute = createRoute({ getParentRoute: () => app, path: "/attention", component: () => <div /> });
  const outboxRoute = createRoute({ getParentRoute: () => app, path: "/outbox", component: () => <div /> });
  const libraryRoute = createRoute({ getParentRoute: () => app, path: "/library", component: () => <div /> });

  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([
        botsRoute,
        botNewRoute,
        botDetailRoute,
        assistantRoute,
        assistantSessionRoute,
        automationsRoute,
        automationNewRoute,
        automationDetailRoute,
        automationEditRoute,
        runsRoute,
        runDetailRoute,
        attentionRoute,
        outboxRoute,
        libraryRoute,
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [initial] }),
  });

  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { router, queryClient };
}

beforeEach(() => {
  chooseLocale("zh-Hans");
  window.localStorage.clear();
  window.sessionStorage.clear();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Bots workbench v2 (SPEC §5.3, §5.4, §5.5.3)", () => {
  it("renders full-width table (no cards, no slug row), displays automationCount, isolates inline Switch and 发起对话 from row navigation, and ignores J/Enter", async () => {
    const toastSuccess = vi.spyOn(toast, "success");
    const disableSpy = vi.fn().mockResolvedValue(
      ok({
        bot: { ...bot1, enabled: false },
        canceledRuns: 1,
        canceledQueuedRuns: 2,
        canceledEvents: 0,
        canceledOutboxTargets: 1,
        canceledPendingActions: 0,
        canceledChatApprovals: 0,
      }),
    );

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1, bot2] });
      if (path === "/api/v1/bots/{botID}") return ok(bot2);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation(disableSpy as never);

    const { router } = renderBotsApp("/bots");

    const table = await screen.findByRole("table", { name: "Bots 表格" });
    const row1 = table.querySelector('[data-bot-row="bot_01cs"]') as HTMLElement;
    expect(row1).not.toBeNull();
    expect(row1.textContent).toContain("客户支持");
    expect(row1.textContent).toContain("跟进重点客户交付承诺");
    expect(row1.textContent).toContain("3");
    expect(row1.textContent).not.toContain(bot1.slug);
    expect(row1.className).not.toContain("bg-selected");

    const switchEl = within(row1).getByRole("switch", { name: "停用 客户支持" });
    fireEvent.click(switchEl);
    expect(router.state.location.pathname).toBe("/bots");
    fireEvent.click(await screen.findByRole("button", { name: "确认停用" }));
    await waitFor(() => expect(disableSpy).toHaveBeenCalledWith("/api/v1/bots/{botID}/disable", { params: { path: { botID: "bot_01cs" } } }));
    expect(toastTexts(toastSuccess)).toContain("已停用「客户支持」，已取消 4 项在途工作");
    expect(router.state.location.pathname).toBe("/bots");

    const chatBtn = within(row1).getByRole("button", { name: /发起对话/ });
    chatBtn.focus();
    fireEvent.keyDown(chatBtn, { key: "Enter" });
    expect(router.state.location.pathname).toBe("/bots");

    fireEvent.click(chatBtn);
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/assistant");
      expect((router.state.location.search as { botID?: string }).botID).toBe("bot_01cs");
    });

    await router.navigate({ to: "/bots" });
    const table2 = await screen.findByRole("table", { name: "Bots 表格" });
    fireEvent.keyDown(window, { key: "j" });
    fireEvent.keyDown(window, { key: "Enter" });
    expect(router.state.location.pathname).toBe("/bots");

    fireEvent.click(within(table2).getByText("告警监测"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_02watch"));
  });

  it("detail page: shows SOUL Markdown reading view first, supports inline edit + Cmd+S + 409 conflict without ETag, 409 delete conflict without raw IDs, and stepper", async () => {
    const runCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1, bot2] });
      if (path === "/api/v1/bots/{botID}") {
        return ok(init?.params?.path?.botID === "bot_02watch" ? bot2 : bot1);
      }
      if (path === "/api/v1/automations") {
        return ok({
          items: [{ id: "auto_1", name: "VIP 客户巡检", botID: "bot_01cs", enabled: true }],
          pagination: {},
        });
      }
      if (path === "/api/v1/runs") {
        runCalls.push(init?.params?.query ?? {});
        return ok({
          runs: [{ id: "run_b1", title: "VIP 客户巡检运行", status: "succeeded", startedAt: "2026-12-20T05:00:00Z", finishedAt: "2026-12-20T05:00:04Z" }],
          queued: [],
          unrecordedTerminals: [],
          pagination: {},
        });
      }
      if (path === "/api/v1/library/files") {
        return ok({
          id: "node_soul_1",
          path: "/bots/customer-support/SOUL",
          kind: "document",
          etag: "etag_v1",
          content: "# 原版 SOUL",
        });
      }
      if (path === "/api/v1/library/files/list") return ok([]);
      if (path === "/api/v1/models") return ok({ items: [] });
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (path: string) => {
      if (path === "/api/v1/library/files") {
        throw new ApiError(409, "etag_conflict", "ETag mismatch");
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "DELETE").mockImplementation((async () => {
      throw new ApiError(409, "conflict", "bot in use", {
        automationIDs: ["auto_1"],
        chatSessionIDs: ["sess_vip_1"],
      });
    }) as never);

    const { router } = renderBotsApp("/bots/bot_01cs");

    expect(await screen.findByText("1 / 2")).toBeTruthy();
    expect(await screen.findByText("VIP 客户巡检运行")).toBeTruthy();
    expect(runCalls.some((q) => q.botID === "bot_01cs" && q.limit === 10)).toBe(true);

    const soulPreview = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-soul-preview]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(soulPreview).getByRole("heading", { name: "原版 SOUL" })).toBeTruthy();
    expect(document.body.textContent).not.toContain("ETag");
    expect(screen.queryByText("高级设置")).toBeNull();
    expect(screen.queryByRole("button", { name: "保存更改" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "编辑" }));
    const soulEditor = await screen.findByLabelText("SOUL 文档内容");
    await setPromptEditorText(soulEditor, "# 我的本地 SOUL 修改");
    fireEvent.keyDown(window, { key: "s", metaKey: true });
    expect(await screen.findByText("SOUL 已在别处被修改。")).toBeTruthy();
    expect(screen.getByRole("button", { name: "载入最新" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "仍然保存" })).toBeTruthy();
    expect(document.querySelector("[data-soul-etag-conflict]")?.textContent).not.toContain("ETag");
    expect(document.querySelector("[data-soul-etag-conflict] pre")).toBeNull();
    expect(soulEditor.textContent).toBe("# 我的本地 SOUL 修改");

    fireEvent.pointerDown(screen.getByRole("button", { name: "页面操作" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "删除 Bot" }));
    fireEvent.click(await screen.findByRole("button", { name: "确认删除" }));
    const conflictEl = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-delete-conflict]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(conflictEl.textContent).toContain("VIP 客户巡检");
    expect(conflictEl.textContent).toContain("1 个对话");
    expect(within(conflictEl).getByRole("link", { name: /打开对话列表/ })).toBeTruthy();
    expect(conflictEl.textContent).not.toContain("sess_vip_1");
    expect(conflictEl.textContent).not.toContain("auto_1");

    fireEvent.click(screen.getByRole("button", { name: "下一条" }));
    fireEvent.click(await screen.findByRole("button", { name: "放弃并离开" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_02watch"));
  });

  it("/bots/new creates a Bot and redirects to /bots/$botID", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1] });
      if (path === "/api/v1/bots/{botID}") return ok({ ...bot1, id: "bot_created", name: "售前顾问", slug: "presales" });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") {
        return ok({ ...bot1, id: "bot_created", name: "售前顾问", slug: "presales" });
      }
      return ok({});
    }) as never);

    const { router } = renderBotsApp("/bots/new");

    const nameInput = await screen.findByLabelText(/名称/);
    fireEvent.change(nameInput, { target: { value: "售前顾问" } });
    fireEvent.click(screen.getByRole("button", { name: "客户跟进与回复起草" }));
    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));

    const done = await screen.findByRole("region", { name: "Bot 已创建" });
    expect(done.textContent).toContain("SOUL 已保存到 bots / customer-support / SOUL。");
    expect(done.textContent).not.toContain("SOUL.md");
    fireEvent.click(within(done).getByRole("button", { name: "稍后再说" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots"));
  });

  it("M1: navigates bidirectionally between AutomationDetail, BotDetail, Automations list, and AutomationNew on the same QueryClient without cache shape collision", async () => {
    const rule = {
      id: "auto_vip_1",
      name: "VIP 客户巡检",
      botID: "bot_01cs",
      trigger: "schedule" as const,
      schedule: "0 9 * * *",
      enabled: true,
      permissionMode: "standard",
      sessionRules: [{ channelID: "ch_1", sessionIDs: [] }],
      action: { kind: "agent" as const, prompt: "Inspect VIP updates" },
      createdAt: "2026-12-17T00:00:00Z",
      updatedAt: "2026-12-17T00:00:00Z",
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1, bot2] });
      if (path === "/api/v1/bots/{botID}") return ok(bot1);
      if (path === "/api/v1/automations") return ok({ items: [rule], pagination: { has_more_after: false } });
      if (path === "/api/v1/automations/{automationID}") return ok(rule);
      if (path === "/api/v1/automations/{automationID}/sessions") return ok({ items: [] });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/channels") return ok({ items: [{ id: "ch_1", name: "Work IM", type: "slack", online: true }] });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/skills") return ok({ items: [] });
      if (path === "/api/v1/library/packages") return ok({ items: [] });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    const { router } = renderBotsApp("/automations/auto_vip_1");

    expect(await screen.findByText("VIP 客户巡检")).toBeTruthy();

    fireEvent.click(screen.getByRole("link", { name: "客户支持" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_01cs"));
    expect(await screen.findByRole("heading", { name: /规则\s*1/ })).toBeTruthy();

    fireEvent.click(screen.getByRole("link", { name: /VIP 客户巡检/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/automations/auto_vip_1"));
    expect(await screen.findByText("1 / 1")).toBeTruthy();

    fireEvent.click(screen.getByRole("link", { name: "客户支持" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_01cs"));
    fireEvent.click(await screen.findByRole("link", { name: "新建规则" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/automations/new"));
    expect(await screen.findByRole("heading", { name: "新建规则" })).toBeTruthy();
  });

  it("M14: refreshes Bots list and Bot detail live on bot.updated events and SSE stream reconnect", async () => {
    const subscribers = new Set<(event: CloudEvent) => void>();
    const reconnects = new Set<() => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      subscribers.add(fn);
      return () => {
        subscribers.delete(fn);
      };
    });
    vi.spyOn(events, "onResync").mockImplementation((fn) => {
      reconnects.add(fn);
      return () => {
        reconnects.delete(fn);
      };
    });

    let bot1Enabled = true;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [{ ...bot1, enabled: bot1Enabled }, bot2] });
      if (path === "/api/v1/bots/{botID}") return ok({ ...bot1, enabled: bot1Enabled });
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      if (path === "/api/v1/models") return ok({ items: [] });
      return ok({ items: [] });
    }) as never);

    const { router } = renderBotsApp("/bots");

    const toggle = await screen.findByRole("switch", { name: "停用 客户支持" });
    expect(toggle.getAttribute("aria-checked")).toBe("true");

    bot1Enabled = false;
    await act(async () => {
      for (const fn of subscribers) {
        fn({ id: "ev_bot_1", type: "bot.updated", source: "/bots/bot_01cs", data: { botID: "bot_01cs" } });
      }
    });

    await waitFor(() => {
      expect(screen.getByRole("switch", { name: "启用 客户支持" }).getAttribute("aria-checked")).toBe("false");
    });

    fireEvent.click(screen.getByRole("button", { name: /客户支持/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_01cs"));
    expect((await screen.findByRole("switch", { name: "启用 客户支持" })).getAttribute("aria-checked")).toBe("false");

    bot1Enabled = true;
    await act(async () => {
      for (const fn of reconnects) fn();
    });

    await waitFor(() => {
      expect(screen.getByRole("switch", { name: "停用 客户支持" }).getAttribute("aria-checked")).toBe("true");
    });
  });

  it("M13: renders English locale across /bots list empty state, /bots/new create flow, and /bots/$botID detail without directional words", async () => {
    chooseLocale("en");
    const toastSuccess = vi.spyOn(toast, "success");
    let createdBot: typeof bot1 | null = null;

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: createdBot ? [createdBot] : [] });
      if (path === "/api/v1/bots/{botID}") return ok(createdBot ?? bot1);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") {
        createdBot = { ...bot1, id: "bot_en_1", name: "Release Bot", slug: "release-bot", automationCount: 0 };
        return ok(createdBot);
      }
      return ok({});
    }) as never);

    const { router } = renderBotsApp("/bots");

    expect(await screen.findByText("No Bots yet")).toBeTruthy();
    expect(screen.getByRole("link", { name: /^Needs attention/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: /^Outbox/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: /^Rules & schedules/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: /^Runs/ })).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/右上角|左上角/);

    const header = screen.getByRole("region", { name: "Page header" });
    expect(within(header).queryByRole("button", { name: "New Bot" })).toBeNull();
    const toolbar = document.querySelector("[data-workbench-toolbar]") as HTMLElement;
    fireEvent.click(within(toolbar).getByRole("button", { name: "New Bot" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/new"));

    fireEvent.change(await screen.findByLabelText(/Name/), { target: { value: "Release Bot" } });
    fireEvent.click(screen.getByRole("button", { name: "Customer follow-up & reply drafting" }));
    fireEvent.click(screen.getByRole("button", { name: /Create Bot/ }));

    const done = await screen.findByRole("region", { name: "Bot created" });
    expect(toastTexts(toastSuccess)).toContain('Created Bot "Release Bot"');
    expect(done.textContent).toContain("SOUL saved to bots / customer-support / SOUL.");
    expect(done.textContent).not.toContain("SOUL.md");
    fireEvent.click(within(done).getByRole("button", { name: "Maybe later" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots"));
    fireEvent.click(await screen.findByRole("button", { name: /Release Bot/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_en_1"));
    expect(await screen.findByText("SOUL")).toBeTruthy();
    expect(screen.getByRole("heading", { name: /Rules\s*0/ })).toBeTruthy();
    expect(screen.getByText("Recent runs")).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/右上角|左上角|关联规则|最近运行/);
  });

  it("M6 & M7: excludes slug from list and detail stepper search, enforces 64-rune ceiling in edit dialog, and uses deterministic BotAvatar tone", async () => {
    const botA = { ...bot1, id: "bot_ops_name", name: "Ops Assistant", slug: "alpha-one", description: "Handles incidents" };
    const botB = { ...bot2, id: "bot_ops_slug", name: "Billing Helper", slug: "ops-only-slug", description: "Handles invoices" };
    const bot64 = { ...bot1, id: "bot_64", name: "甲".repeat(64), slug: "sixty-four", description: "64 rune bot", model: "" };
    const patchCalls: Array<{ body?: Record<string, unknown> }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [botA, botB, bot64] });
      if (path === "/api/v1/bots/{botID}") {
        const id = init?.params?.path?.botID;
        return ok([botA, botB, bot64].find((b) => b.id === id) ?? botA);
      }
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [{ info: { id: "fast", name: "Fast" } }] });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PATCH").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      patchCalls.push({ body: init?.body });
      return ok({ ...bot64, ...(init?.body ?? {}), updatedAt: "2026-12-20T05:00:00Z" });
    }) as never);

    const { router } = renderBotsApp("/bots");
    const searchInput = await screen.findByPlaceholderText("搜索 Bot 名称或介绍");
    expect(searchInput.getAttribute("placeholder")).not.toContain("标识");
    fireEvent.change(searchInput, { target: { value: "ops" } });

    const table = screen.getByRole("table", { name: "Bots 表格" });
    expect(within(table).getByText("Ops Assistant")).toBeTruthy();
    expect(within(table).queryByText("Billing Helper")).toBeNull();

    const presetObj = defaultBotAvatarPreset("bot_ops_name");
    const expectedPreset = `${presetObj.mascot}/${presetObj.color}`;
    const listAvatar = document.querySelector<HTMLElement>('[data-bot-row="bot_ops_name"] [data-bot-avatar="Ops Assistant"]');
    expect(listAvatar).not.toBeNull();
    expect(listAvatar?.getAttribute("aria-hidden")).toBe("true");
    expect(listAvatar?.getAttribute("data-bot-avatar-preset")).toBe(expectedPreset);

    fireEvent.click(within(table).getByText("Ops Assistant"));
    await waitFor(() => expect(router.state.location.pathname).toBe("/bots/bot_ops_name"));
    expect(await screen.findByText("1 / 1")).toBeTruthy();
    expect((screen.getByRole("button", { name: "下一条" }) as HTMLButtonElement).disabled).toBe(true);

    const detailAvatar = document.querySelector<HTMLElement>('[data-bot-detail-article] [data-bot-avatar="Ops Assistant"]');
    expect(detailAvatar).not.toBeNull();
    expect(detailAvatar?.getAttribute("aria-hidden")).toBe("true");
    expect(detailAvatar?.getAttribute("data-bot-avatar-preset")).toBe(expectedPreset);

    await router.navigate({ to: "/automations" });
    const railAvatar = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-automation-subnav] [data-bot-avatar="Ops Assistant"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(railAvatar.getAttribute("aria-hidden")).toBe("true");
    expect(railAvatar.getAttribute("data-bot-avatar-preset")).toBe(expectedPreset);

    await router.navigate({ to: "/bots/$botID", params: { botID: "bot_64" } });
    await screen.findByRole("heading", { name: "甲".repeat(64) });
    fireEvent.pointerDown(screen.getByRole("button", { name: "页面操作" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "编辑资料" }));
    const dialog = await screen.findByRole("dialog");

    fireEvent.change(within(dialog).getByLabelText(/名称/), { target: { value: "甲".repeat(65) } });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存" }));
    expect((await within(dialog).findByRole("alert")).textContent).toContain("64");
    expect(patchCalls).toHaveLength(0);

    fireEvent.change(within(dialog).getByLabelText(/名称/), { target: { value: "甲".repeat(64) } });
    const modelTrigger = within(dialog).getByLabelText("默认模型") as HTMLButtonElement;
    await waitFor(() => expect(modelTrigger.disabled).toBe(false));
    fireEvent.click(modelTrigger);
    fireEvent.click(await screen.findByRole("option", { name: /Fast/ }));
    fireEvent.click(within(dialog).getByRole("button", { name: "保存" }));
    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0].body).toEqual({ model: "fast" });
  });

  it("lets users pick mascot and color presets on /bots/new and in BotEditDialog", async () => {
    const postBodies: Array<Record<string, unknown>> = [];
    const patchBodies: Array<Record<string, unknown>> = [];
    let currentBot = { ...bot1, avatar: "preset:fox/sky" };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [currentBot] });
      if (path === "/api/v1/bots/{botID}") return ok(currentBot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/mcp/servers") return ok({ items: [] });
      if (path === "/api/v1/library/files/read") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/bots") {
        const body = init?.body ?? {};
        postBodies.push(body);
        return ok({
          ...bot1,
          id: "bot_avatar_created",
          name: String(body.name ?? ""),
          avatar: String(body.avatar ?? ""),
          slug: "avatar-created",
        });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PATCH").mockImplementation((async (_path: string, init?: { body?: Record<string, unknown> }) => {
      const body = init?.body ?? {};
      patchBodies.push(body);
      currentBot = { ...currentBot, ...(body as Partial<typeof currentBot>), updatedAt: "2026-12-21T05:00:00Z" };
      return ok(currentBot);
    }) as never);

    const { router } = renderBotsApp("/bots/new");
    const pickerTrigger = await screen.findByRole("button", { name: "更换头像" });
    fireEvent.click(pickerTrigger);
    fireEvent.click(await screen.findByRole("button", { name: "小猫头鹰" }));
    fireEvent.click(screen.getByRole("button", { name: "薄荷" }));
    expect(document.querySelector('[data-bot-avatar-preview] [data-bot-avatar-preset="owl/mint"]')).not.toBeNull();

    fireEvent.change(screen.getByLabelText(/名称/), { target: { value: "巡检猫头鹰" } });
    fireEvent.click(screen.getByRole("button", { name: "通道巡检与日报汇总" }));
    fireEvent.click(screen.getByRole("button", { name: /创建 Bot/ }));

    await waitFor(() => expect(postBodies).toHaveLength(1));
    expect(postBodies[0].avatar).toBe("preset:owl/mint");

    await router.navigate({ to: "/bots/$botID", params: { botID: bot1.id } });
    await screen.findByRole("heading", { name: bot1.name });
    fireEvent.pointerDown(screen.getByRole("button", { name: "页面操作" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "编辑资料" }));
    const dialog = await screen.findByRole("dialog");

    fireEvent.click(within(dialog).getByRole("button", { name: "更换头像" }));
    fireEvent.click(await screen.findByRole("button", { name: "小机器人" }));
    fireEvent.click(screen.getByRole("button", { name: "蜜桃" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "保存" }));

    await waitFor(() => expect(patchBodies).toHaveLength(1));
    expect(patchBodies[0]).toEqual({ avatar: "preset:robot/peach" });
  });

  it("M1: locks SOUL textarea while PUT is in flight so receipt never swallows edits and re-read matches saved content", async () => {
    let remoteContent = "# Initial SOUL";
    let remoteEtag = "etag-v1";
    const putContents: string[] = [];
    let releasePut: (() => void) | null = null;

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1] });
      if (path === "/api/v1/bots/{botID}") return ok(bot1);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/library/files") {
        return ok({
          id: "node_soul_m1",
          path: "/bots/customer-support/SOUL",
          name: "SOUL",
          kind: "document",
          content: remoteContent,
          etag: remoteEtag,
        });
      }
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: { content?: string } }) => {
      const submitted = init?.body?.content ?? "";
      putContents.push(submitted);
      await new Promise<void>((resolve) => {
        releasePut = resolve;
      });
      remoteContent = submitted;
      remoteEtag = "etag-v2";
      return ok({ status: "committed", items: [{ id: "node_soul_m1", etag: remoteEtag }] });
    }) as never);

    renderBotsApp("/bots/bot_01cs");

    const previewBefore = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-soul-preview]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(previewBefore).getByRole("heading", { name: "Initial SOUL" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "编辑" }));
    const editor = await screen.findByLabelText("SOUL 文档内容");
    await setPromptEditorText(editor, "# First changed");
    fireEvent.keyDown(window, { key: "s", metaKey: true });

    await waitFor(() => expect(editor.getAttribute("contenteditable")).toBe("false"));
    expect(editor.getAttribute("aria-disabled")).toBe("true");
    expect(putContents).toEqual(["# First changed"]);

    await setPromptEditorText(editor, "# First changed twice");
    expect(putContents).toEqual(["# First changed"]);

    await act(async () => {
      releasePut?.();
    });

    const previewAfter = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-soul-preview]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(previewAfter).getByRole("heading", { name: "First changed" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "编辑" }));
    const reopened = await screen.findByLabelText("SOUL 文档内容");
    expect(reopened.textContent).toBe("# First changed");
  });

  it("M2: suppresses SOUL Cmd+S while Edit Profile dialog is open and saves normally after closing dialog", async () => {
    const putCalls: Array<{ content?: string }> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1] });
      if (path === "/api/v1/bots/{botID}") return ok(bot1);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/library/files") {
        return ok({
          id: "node_soul_m2",
          path: "/bots/customer-support/SOUL",
          name: "SOUL",
          kind: "document",
          content: "# Original SOUL",
          etag: "etag-m2-v1",
        });
      }
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init?: { body?: { content?: string } }) => {
      putCalls.push({ content: init?.body?.content });
      return ok({ status: "committed", items: [{ id: "node_soul_m2", etag: "etag-m2-v2" }] });
    }) as never);

    renderBotsApp("/bots/bot_01cs");

    await waitFor(() => expect(document.querySelector("[data-bot-soul-preview]")).not.toBeNull());
    fireEvent.click(screen.getByRole("button", { name: "编辑" }));
    const soulEditor = await screen.findByLabelText("SOUL 文档内容");
    await setPromptEditorText(soulEditor, "# Unsaved local SOUL");

    fireEvent.pointerDown(screen.getByRole("button", { name: "页面操作" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "编辑资料" }));
    const dialog = await screen.findByRole("dialog");
    const nameInput = within(dialog).getByLabelText(/名称/) as HTMLInputElement;
    nameInput.focus();
    fireEvent.change(nameInput, { target: { value: "客户支持改名" } });
    fireEvent.keyDown(nameInput, { key: "s", metaKey: true, bubbles: true });
    fireEvent.keyDown(window, { key: "s", metaKey: true });

    expect(putCalls).toHaveLength(0);

    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    const stillOpenEditor = screen.getByLabelText("SOUL 文档内容");
    expect(stillOpenEditor.textContent).toBe("# Unsaved local SOUL");

    stillOpenEditor.focus();
    fireEvent.keyDown(stillOpenEditor, { key: "s", metaKey: true, bubbles: true });
    await waitFor(() => expect(putCalls).toHaveLength(1));
    expect(putCalls[0].content).toBe("# Unsaved local SOUL");
  });

  it("M4: uses historical startedAt for header last-run summary even when 1 or >=5 queued runs precede it, and shows Never only when none started", async () => {
    const botNever = { ...bot2, id: "bot_never", slug: "never-ran", name: "未运行助手" };
    const queuedOne = [
      { id: "run_q1", title: "排队任务 1", status: "queued", trigger: "schedule", queuedAt: "2026-12-20T05:00:00Z" },
    ];
    const queuedSix = Array.from({ length: 6 }, (_, i) => ({
      id: `run_q6_${i + 1}`,
      title: `排队任务 ${i + 1}`,
      status: "queued",
      trigger: "schedule",
      queuedAt: `2026-12-20T05:0${i}:00Z`,
    }));
    const historicalRun = {
      id: "run_hist_1",
      title: "历史完成任务",
      status: "succeeded",
      trigger: "schedule",
      startedAt: "2026-12-20T04:00:00Z",
      finishedAt: "2026-12-20T04:00:05Z",
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1, bot2, botNever] });
      if (path === "/api/v1/bots/{botID}") {
        const id = init?.params?.path?.botID;
        return ok([bot1, bot2, botNever].find((b) => b.id === id) ?? bot1);
      }
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") {
        const botID = init?.params?.query?.botID;
        if (botID === "bot_01cs") {
          return ok({ items: [historicalRun], runs: [historicalRun], queued: queuedOne, unrecordedTerminals: [], pagination: {} });
        }
        if (botID === "bot_02watch") {
          return ok({ items: [historicalRun], runs: [historicalRun], queued: queuedSix, unrecordedTerminals: [], pagination: {} });
        }
        return ok({ items: [], runs: [], queued: queuedOne, unrecordedTerminals: [], pagination: {} });
      }
      if (path === "/api/v1/library/files") throw new ApiError(404, "not_found", "not found");
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    const { router } = renderBotsApp("/bots/bot_01cs");
    await screen.findByText("历史完成任务");
    expect(screen.getByRole("heading", { level: 1, name: "客户支持" })).toBeTruthy();
    const libSubtree = document.querySelector<HTMLElement>("[data-bot-library-subtree]")!;
    expect(libSubtree.textContent).toContain("bots/customer-support/");
    expect(libSubtree.textContent).not.toContain("bots/客户支持/");
    expect(screen.getByText("排队任务 1")).toBeTruthy();
    const article1 = document.querySelector<HTMLElement>("[data-bot-detail-article]")!;
    expect(article1.textContent).not.toContain("最近运行 还没有");

    await router.navigate({ to: "/bots/$botID", params: { botID: "bot_02watch" } });
    await screen.findByText("排队任务 1");
    const article2 = document.querySelector<HTMLElement>("[data-bot-detail-article]")!;
    expect(article2.textContent).not.toContain("最近运行 还没有");

    await router.navigate({ to: "/bots/$botID", params: { botID: "bot_never" } });
    await screen.findByRole("heading", { name: "未运行助手" });
    await waitFor(() => {
      const article3 = document.querySelector<HTMLElement>("[data-bot-detail-article]")!;
      expect(article3.textContent).toContain("最近运行 还没有");
    });
  });

  it("W-B: autoFocuses SOUL PromptInput on first Edit click without overflow-hidden clipping, opens downward menus with mouse/keyboard selection, saves via single PUT, and renders @bot link + plain /skill in read-only view", async () => {
    const putCalls: Array<{ path: string; body?: Record<string, unknown> }> = [];
    let currentSoul = "请遵循 /review 并配合 @[客服](morning://bots/bot_x) 处理。";
    const botEast = {
      ...bot2,
      id: "bot_east",
      slug: "客服-华东",
      name: "客服[华东]",
      description: "华东重点客户",
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [bot1, botEast] });
      if (path === "/api/v1/bots/{botID}") return ok(bot1);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/directory") return ok({ items: [] });
      if (path === "/api/v1/skills") {
        return ok({
          items: [
            { id: "review", name: "回复审查", description: "检查语气", content: "REVIEW_BODY", source: "user", disabled: false, overridden: false, readOnly: false },
            { id: "extra", name: "附加检查", description: "核对价格", content: "EXTRA_BODY", source: "user", disabled: false, overridden: false, readOnly: false },
            { id: "support", name: "客服模板", description: "标准话术", content: "SUPPORT_BODY", source: "user", disabled: false, overridden: false, readOnly: false },
            { id: "demo", name: "示例技能", description: "演示", content: "DEMO_BODY", source: "user", disabled: false, overridden: false, readOnly: false },
          ],
          pagination: {},
        });
      }
      if (path === "/api/v1/library/files") {
        return ok({
          id: "node_soul_wb",
          path: "/bots/customer-support/SOUL",
          name: "SOUL",
          kind: "document",
          content: currentSoul,
          etag: "etag-wb-1",
        });
      }
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      putCalls.push({ path, body: init?.body });
      currentSoul = String(init?.body?.content ?? "");
      return ok({ status: "committed", items: [{ id: "node_soul_wb", etag: "etag-wb-2" }] });
    }) as never);

    renderBotsApp("/bots/bot_01cs");

    const preview = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-bot-soul-preview]");
      expect(el).not.toBeNull();
      return el!;
    });
    const botLink = within(preview).getByRole("link", { name: "客服" });
    expect(botLink.getAttribute("href")).toBe("/bots/bot_x");
    expect(preview.textContent).toContain("/review");
    expect(within(preview).queryByRole("link", { name: "/review" })).toBeNull();

    const soulCard = document.querySelector<HTMLElement>("[data-bot-soul-editor]")!;
    expect(soulCard.className).not.toContain("overflow-hidden");

    fireEvent.click(screen.getByRole("button", { name: "编辑" }));
    const editor = await screen.findByLabelText("SOUL 文档内容");
    await waitFor(() => expect(document.activeElement).toBe(editor));

    await setPromptEditorText(editor, "新规程 /");
    const skillListbox = await screen.findByRole("listbox", { name: "技能" });
    expect(skillListbox.getAttribute("data-placement")).toBe("bottom");
    expect(skillListbox.className).toContain("top-full");
    expect(skillListbox.className).not.toContain("bottom-full");
    const skillOptions = within(skillListbox).getAllByRole("option");
    expect(skillOptions).toHaveLength(4);
    fireEvent.click(skillOptions[0]);

    await appendPromptEditorText(editor, "并咨询 @");
    const atListbox = await screen.findByRole("listbox", { name: "引用补全" });
    expect(atListbox.getAttribute("data-placement")).toBe("bottom");
    expect(atListbox.className).toContain("top-full");
    expect(atListbox.className).not.toContain("bottom-full");
    const atOptions = within(atListbox).getAllByRole("option");
    expect(atOptions[0].textContent).toContain("客户支持");
    expect(atOptions[1].textContent).toContain("客服[华东]");
    fireEvent.keyDown(editor, { key: "ArrowDown" });
    expect(atOptions[1].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editor, { key: "Enter" });

    await waitFor(() => expect(document.body.textContent).toContain("未保存"));
    fireEvent.keyDown(window, { key: "s", metaKey: true });

    await waitFor(() => expect(putCalls).toHaveLength(1));
    expect(putCalls[0].path).toBe("/api/v1/library/files");
    expect(putCalls[0].body).toMatchObject({
      ref: { nodeID: "node_soul_wb" },
      ifMatch: "etag-wb-1",
      content: "新规程 /review 并咨询 @[客服华东](morning://bots/bot_east) ",
    });
  });

  it("renders bot.description mentions as plain @Label without raw library:// or morning:// URIs on list and detail views", async () => {
    const botWithMentionDesc = {
      ...bot1,
      description: "依据 @[客户手册](library://topic/客户手册) 回复并协同 @[客服华东](morning://bots/bot_east)",
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/attention") return ok({ items: [], counts: { all: 0, outbox: 0, action: 0, question: 0, attention: 0 } });
      if (path === "/api/v1/bots") return ok({ items: [botWithMentionDesc] });
      if (path === "/api/v1/bots/{botID}") return ok(botWithMentionDesc);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/runs") return ok({ items: [], runs: [], queued: [], unrecordedTerminals: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/library/files") {
        return ok({
          id: "node_soul_desc",
          path: "/bots/customer-support/SOUL",
          name: "SOUL",
          kind: "document",
          content: "# 客户支持\n\n内容",
          etag: "etag-1",
        });
      }
      if (path === "/api/v1/library/files/list") return ok([]);
      return ok({ items: [] });
    }) as never);

    renderBotsApp("/bots");
    const row = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-bot-row="bot_01cs"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(row.textContent).toContain("依据 @客户手册 回复并协同 @客服华东");
    expect(row.textContent).not.toContain("library://");
    expect(row.textContent).not.toContain("morning://");

    cleanup();
    renderBotsApp("/bots/bot_01cs");
    const desc = await screen.findByText("依据 @客户手册 回复并协同 @客服华东");
    expect(desc.textContent).not.toContain("library://");
    expect(desc.textContent).not.toContain("morning://");
  });
});
