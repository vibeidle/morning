// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AppLayout } from "@/components/layout/app-layout";
import { SettingsShell } from "@/components/settings/settings-surface";
import { client } from "@/lib/api";
import { DEFAULT_NOTIFICATION_CONFIG, type NotificationConfigResp, type NotificationDeliveriesResp, type NotificationHealthResp } from "@/lib/notifications";
import { chooseLocale } from "@/locales/locale-state";
import AdminNotificationsPage from "@/pages/admin-notifications";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;

function renderNotificationsPage({
  configResp,
  healthResp,
  deliveriesResp,
}: {
  configResp?: NotificationConfigResp;
  healthResp?: NotificationHealthResp;
  deliveriesResp?: NotificationDeliveriesResp;
} = {}) {
  const cfg: NotificationConfigResp = configResp ?? {
    config: DEFAULT_NOTIFICATION_CONFIG,
    desktopSupported: true,
  };
  const health: NotificationHealthResp = healthResp ?? { activeCount: 0, items: [] };
  const deliveries: NotificationDeliveriesResp = deliveriesResp ?? { items: [], hasMore: false };

  const getSpy = vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/notifications/config") return reply(cfg);
    if (path === "/api/v1/notifications/health") return reply(health);
    if (path === "/api/v1/notifications/deliveries") return reply(deliveries);
    if (path === "/api/v1/channels") {
      return reply({
        items: [
          { id: "ch_feishu", type: "feishu", name: "飞书-售后协同", online: true },
          { id: "ch_tg", type: "telegram", name: "acme_support_bot", online: false },
        ],
      });
    }
    if (path === "/api/v1/channels/{channelID}/sessions") {
      return reply({
        items: [
          { id: "s_ops", name: "值班运维 On-call", groupID: "g_1" },
          { id: "s_dm", name: "Ops 私人备忘", contactID: "c_1" },
        ],
      });
    }
    return reply({ items: [], pagination: {} });
  });

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

  const root = createRootRoute({ component: AppLayout });
  const settings = createRoute({ getParentRoute: () => root, id: "settings", component: SettingsShell });
  const notifRoute = createRoute({ getParentRoute: () => settings, path: "/admin/notifications", component: AdminNotificationsPage });
  const webhooksRoute = createRoute({ getParentRoute: () => settings, path: "/webhooks", component: () => <h1>Webhooks</h1> });
  const router = createRouter({
    routeTree: root.addChildren([settings.addChildren([notifRoute, webhooksRoute])]),
    history: createMemoryHistory({ initialEntries: ["/admin/notifications"] }),
  });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { ...view, queryClient, router, getSpy };
}

beforeEach(() => {
  chooseLocale("zh-Hans");
  window.matchMedia = ((media: string) => ({
    matches: media.includes("min-width: 720px") || media.includes("min-width: 960px"),
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

afterEach(() => {
  cleanup();
  delete window.morningBridge;
  delete window.mygo;
  chooseLocale("");
  localStorage.clear();
  vi.restoreAllMocks();
});

describe("AdminNotificationsPage", () => {
  it("renders Ops Health above <form> and Recent Deliveries below <form> with calm empty defaults", async () => {
    const { container } = renderNotificationsPage();
    expect(await screen.findByText("当前运行正常")).toBeTruthy();
    expect(screen.getByText("还没有投递记录")).toBeTruthy();

    const form = container.querySelector("form");
    const health = container.querySelector("[data-notifications-health]");
    const deliveries = container.querySelector("[data-notifications-deliveries]");
    expect(form).not.toBeNull();
    expect(health).not.toBeNull();
    expect(deliveries).not.toBeNull();
    expect(form!.contains(health!)).toBe(false);
    expect(form!.contains(deliveries!)).toBe(false);

    const footer = container.querySelector("[data-settings-sticky-footer]")!;
    expect(footer.textContent).not.toContain("·");
    expect(footer.textContent).not.toContain("有未保存的更改");
  });

  it("disables Send test when dirty, preserves routing values when disabling channels, and validates primary IM chat", async () => {
    renderNotificationsPage();
    await screen.findByText("当前运行正常");

    expect(screen.getByText("出口未启用")).toBeTruthy();
    const opsIMSwitch = screen.getByRole("switch", { name: "运维健康：IM" });
    expect(opsIMSwitch.getAttribute("aria-checked")).toBe("true");
    expect((opsIMSwitch as HTMLButtonElement).disabled).toBe(true);

    fireEvent.click(screen.getByRole("switch", { name: "IM 提醒会话" }));
    expect(await screen.findByText("保存后可发送测试")).toBeTruthy();
    expect(screen.getByText("有未保存的更改")).toBeTruthy();
    for (const btn of screen.getAllByRole("button", { name: "发送测试" })) {
      expect((btn as HTMLButtonElement).disabled).toBe(true);
    }
    expect((screen.getByRole("switch", { name: "运维健康：IM" }) as HTMLButtonElement).disabled).toBe(false);
    expect(screen.getByRole("switch", { name: "运维健康：IM" }).getAttribute("aria-checked")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    expect(await screen.findByText("请选择主提醒会话")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    expect(screen.queryByText("有未保存的更改")).toBeNull();
    expect(screen.getByRole("switch", { name: "IM 提醒会话" }).getAttribute("aria-checked")).toBe("false");
  });

  it("displays desktop permission denied inline error from WebBridge.TestNotification", async () => {
    Object.defineProperty(window, "morningBridge", {
      configurable: true,
      value: {
        version: 1,
        localAdministrator: true,
        request: vi.fn(),
        stream: vi.fn(),
        channel: vi.fn(() => ({ close: vi.fn(), [Symbol.asyncIterator]: () => (async function* () {})() })),
        events: vi.fn(async () => {}),
      },
    });
    Object.defineProperty(window, "mygo", {
      configurable: true,
      value: {
        call: vi.fn().mockResolvedValue({ status: "denied", error: "notifications_denied" }),
      },
    });

    renderNotificationsPage();
    await screen.findByText("当前运行正常");

    const desktopTestBtn = screen.getAllByRole("button", { name: "发送测试" })[0]!;
    fireEvent.click(desktopTestBtn);
    expect(await screen.findByText("系统未允许 Morning 发送通知。请在系统设置中开启后重试。")).toBeTruthy();
  });

  it("renders active faults, mute/unmute, dismiss, and humanized delivery receipts including test category", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({ deleted: true }));
    const { container } = renderNotificationsPage({
      healthResp: {
        activeCount: 2,
        items: [
          {
            dedupKey: "ops:channel_offline:ch_1",
            kind: "channel_offline",
            sourceID: "ch_1",
            title: "Telegram 通道持续离线",
            summary: "acme_support_bot",
            link: "/channels/ch_1/info",
            firstTriggeredAt: new Date(Date.now() - 3600_000).toISOString(),
            updatedAt: new Date().toISOString(),
          },
          {
            dedupKey: "ops:outbox_failed",
            kind: "outbox_failed",
            sourceID: "",
            title: "发件箱有 3 条发送失败",
            summary: "最近 1 条发往 Acme EU (prod)",
            link: "/outbox?status=failed",
            firstTriggeredAt: new Date(Date.now() - 1800_000).toISOString(),
            mutedUntil: new Date(Date.now() + 86_400_000).toISOString(),
            updatedAt: new Date().toISOString(),
          },
        ],
      },
      deliveriesResp: {
        hasMore: false,
        items: [
          {
            id: "ntf_1",
            dedupKey: "test:desktop",
            category: "test",
            kind: "test",
            channelKind: "desktop",
            status: "dispatched",
            title: "测试通知",
            summary: "ok",
            link: "/admin/notifications",
            createdAt: new Date().toISOString(),
          },
          {
            id: "ntf_2",
            dedupKey: "ops:channel_offline:ch_1",
            category: "ops",
            kind: "channel_offline",
            channelKind: "im",
            status: "skipped",
            title: "Telegram 通道持续离线",
            summary: "",
            link: "",
            error: "im_target_offline",
            createdAt: new Date().toISOString(),
          },
        ],
      },
    });

    await vi.waitFor(() => expect(container.querySelector("[data-notifications-health]")).not.toBeNull());
    const healthSection = within(container.querySelector("[data-notifications-health]")! as HTMLElement);
    expect(await healthSection.findByText("Telegram 通道持续离线")).toBeTruthy();
    expect(healthSection.getByText("已静默")).toBeTruthy();
    expect(healthSection.getByRole("button", { name: "查看通道" })).toBeTruthy();
    expect(healthSection.getByRole("button", { name: "查看记录" })).toBeTruthy();

    fireEvent.click(healthSection.getByRole("button", { name: "静默 24 小时" }));
    await vi.waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/states/mute", {
        body: { dedupKey: "ops:channel_offline:ch_1", durationHours: 24 },
      }),
    );

    const deliveriesSection = within(container.querySelector("[data-notifications-deliveries]")! as HTMLElement);
    expect(await deliveriesSection.findByText("测试通知")).toBeTruthy();
    expect(deliveriesSection.getByText(/测试 · 桌面/)).toBeTruthy();
    expect(deliveriesSection.getByText(/主、备会话均离线/)).toBeTruthy();
    expect(deliveriesSection.getByText("已派发")).toBeTruthy();
    expect(deliveriesSection.getByText("已跳过")).toBeTruthy();
  });
});
