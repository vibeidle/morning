// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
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
  configPromise,
  healthResp,
  deliveriesResp,
}: {
  configResp?: NotificationConfigResp;
  configPromise?: Promise<NotificationConfigResp>;
  healthResp?: NotificationHealthResp;
  deliveriesResp?: NotificationDeliveriesResp;
} = {}) {
  const cfg: NotificationConfigResp = configResp ?? {
    config: DEFAULT_NOTIFICATION_CONFIG,
    desktopSupported: true,
  };
  const health: NotificationHealthResp = healthResp ?? { activeCount: 0, items: [] };
  const deliveries: NotificationDeliveriesResp = deliveriesResp ?? { items: [], hasMore: false };

  const getSpy = vi.spyOn(client, "GET").mockImplementation(async (path: string, init?: unknown) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/notifications/config") {
      if (configPromise) return reply(await configPromise);
      return reply(cfg);
    }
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
    if (path === "/api/v1/channels/{channelID}/sessions/search") {
      const params = (init as { params?: { path?: { channelID?: string }; query?: { q?: string } } } | undefined)?.params;
      const q = (params?.query?.q ?? "").toLowerCase();
      if (params?.path?.channelID === "ch_feishu" && (q.includes("运维专线") || q.includes("华东备注"))) {
        return reply({
          channelID: "ch_feishu",
          items: [
            {
              id: "s52",
              name: "运维专线",
              remark: "华东备注",
              kind: "group",
              source: "directory",
            },
          ],
        });
      }
      return reply({ channelID: params?.path?.channelID ?? "", items: [] });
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
    expect(await screen.findByRole("button", { name: "保存" })).toBeTruthy();
    expect(screen.getByText("还没有投递记录")).toBeTruthy();

    const form = container.querySelector("form");
    const health = container.querySelector("[data-notifications-health]");
    const deliveries = container.querySelector("[data-notifications-deliveries]");
    expect(form).not.toBeNull();
    expect(form!.className).toContain("border-t");
    expect(form!.className).toContain("pt-5");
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
    await screen.findByRole("switch", { name: "IM 提醒会话" });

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
    await screen.findByRole("switch", { name: "桌面通知" });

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

  it("reports failed and skipped test responses truthfully and humanizes outbox_not_found", async () => {
    const errToast = vi.spyOn(toast, "error").mockImplementation(() => "");
    const okToast = vi.spyOn(toast, "success").mockImplementation(() => "");
    vi.spyOn(client, "POST").mockResolvedValueOnce(
      reply({ channel: "im", status: "failed", error: "outbox_failed" }),
    );

    const { container } = renderNotificationsPage({
      configResp: {
        desktopSupported: true,
        config: {
          ...DEFAULT_NOTIFICATION_CONFIG,
          imEnabled: true,
          imPrimary: { channelID: "ch_feishu", sessionID: "s_ops" },
        },
        imPrimaryInfo: {
          channelID: "ch_feishu",
          channelName: "飞书-售后协同",
          online: true,
          sessionID: "s_ops",
          sessionName: "值班运维 On-call",
        },
      },
      deliveriesResp: {
        hasMore: false,
        items: [
          {
            id: "ntf_missing",
            dedupKey: "test:im",
            category: "test",
            kind: "test",
            channelKind: "im",
            status: "failed",
            title: "测试通知",
            error: "outbox_not_found",
            createdAt: new Date().toISOString(),
          },
        ],
      },
    });

    await screen.findByText("当前运行正常");
    await screen.findByRole("switch", { name: "IM 提醒会话" });

    const testButtons = screen.getAllByRole("button", { name: "发送测试" });
    fireEvent.click(testButtons[1]!);
    await vi.waitFor(() => expect(errToast).toHaveBeenCalled());
    expect(okToast).not.toHaveBeenCalled();
    expect(errToast.mock.calls[0]?.[0]).toContain("发送失败");

    const deliveriesSection = within(container.querySelector("[data-notifications-deliveries]")! as HTMLElement);
    expect(await deliveriesSection.findByText(/未找到对应的发件箱任务/)).toBeTruthy();
  });

  it("searches sessions beyond the first 50 via server search endpoint and selects match", async () => {
    const putSpy = vi.spyOn(client, "PUT").mockImplementation(async (_path, init) => {
      const body = (init as { body?: NotificationConfigResp["config"] } | undefined)?.body;
      return reply({ desktopSupported: true, config: body ?? DEFAULT_NOTIFICATION_CONFIG });
    });

    const { getSpy } = renderNotificationsPage();
    await screen.findByText("当前运行正常");
    await screen.findByRole("switch", { name: "IM 提醒会话" });

    fireEvent.click(screen.getByRole("switch", { name: "IM 提醒会话" }));
    fireEvent.click(screen.getByRole("combobox", { name: "主提醒会话" }));

    const searchInput = await screen.findByPlaceholderText("搜索群名、人名、备注或会话 ID");
    fireEvent.change(searchInput, { target: { value: "运维专线" } });

    const option = await screen.findByRole("option", { name: /运维专线/ });
    expect(getSpy).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/sessions/search",
      expect.objectContaining({
        params: expect.objectContaining({
          path: { channelID: "ch_feishu" },
          query: expect.objectContaining({ q: "运维专线" }),
        }),
      }),
    );

    fireEvent.click(option);
    expect(screen.getByRole("combobox", { name: "主提醒会话" }).textContent).toContain("运维专线");

    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await vi.waitFor(() =>
      expect(putSpy).toHaveBeenCalledWith(
        "/api/v1/notifications/config",
        expect.objectContaining({
          body: expect.objectContaining({
            imEnabled: true,
            imPrimary: { channelID: "ch_feishu", sessionID: "s52" },
          }),
        }),
      ),
    );
  });

  it("blocks editing before initial config GET completes and locks controls during in-flight PUT", async () => {
    let resolveConfig!: (v: NotificationConfigResp) => void;
    const pendingConfig = new Promise<NotificationConfigResp>((resolve) => {
      resolveConfig = resolve;
    });

    const { container } = renderNotificationsPage({ configPromise: pendingConfig });
    expect(await screen.findByText("正在加载通知设置…")).toBeTruthy();
    expect(container.querySelector("form")).toBeNull();
    expect(screen.queryByRole("button", { name: "保存" })).toBeNull();

    resolveConfig({
      desktopSupported: true,
      config: {
        ...DEFAULT_NOTIFICATION_CONFIG,
        imEnabled: true,
        imPrimary: { channelID: "ch_feishu", sessionID: "s_ops" },
      },
      imPrimaryInfo: {
        channelID: "ch_feishu",
        channelName: "飞书-售后协同",
        online: true,
        sessionID: "s_ops",
        sessionName: "值班运维 On-call",
      },
    });

    const silentSwitch = await screen.findByRole("switch", { name: "静音通知" });
    expect(screen.getByRole("switch", { name: "IM 提醒会话" }).getAttribute("aria-checked")).toBe("true");

    let resolvePut!: (v: unknown) => void;
    vi.spyOn(client, "PUT").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePut = resolve;
        }) as never,
    );

    fireEvent.click(silentSwitch);
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    const webhookSwitch = screen.getByRole("switch", { name: "Webhook 联动" }) as HTMLButtonElement;
    await vi.waitFor(() => expect(webhookSwitch.disabled).toBe(true));
    expect((screen.getByRole("combobox", { name: "主提醒会话" }) as HTMLButtonElement).disabled).toBe(true);

    resolvePut(
      reply({
        desktopSupported: true,
        config: {
          ...DEFAULT_NOTIFICATION_CONFIG,
          desktopSilent: true,
          imEnabled: true,
          imPrimary: { channelID: "ch_feishu", sessionID: "s_ops" },
        },
      }),
    );

    await vi.waitFor(() => expect(webhookSwitch.disabled).toBe(false));
    expect(webhookSwitch.getAttribute("aria-checked")).toBe("true");
  });

  it("preserves form, unsaved draft, and dirty leave guard when background config refetch fails", async () => {
    let failConfig = false;
    const { container, queryClient, router } = renderNotificationsPage();
    const baseGetImpl = vi.mocked(client.GET).getMockImplementation() as (
      path: string,
      init?: unknown,
    ) => Promise<unknown>;
    vi.mocked(client.GET).mockImplementation(async (path: string, init?: unknown) => {
      if (path === "/api/v1/notifications/config" && failConfig) {
        return {
          error: { code: "unavailable", message: "503" },
          response: new Response(null, { status: 503 }),
        } as never;
      }
      return (await baseGetImpl(path, init)) as never;
    });

    const silentSwitch = await screen.findByRole("switch", { name: "静音通知" });
    fireEvent.click(silentSwitch);
    expect(screen.getByText("有未保存的更改")).toBeTruthy();
    expect(silentSwitch.getAttribute("aria-checked")).toBe("true");

    failConfig = true;
    await queryClient.refetchQueries({ queryKey: ["notifications", "config"] });

    await vi.waitFor(() =>
      expect(container.querySelector("[data-notifications-config-refetch-error]")).not.toBeNull(),
    );
    expect(container.querySelector("form")).not.toBeNull();
    expect(screen.getByRole("switch", { name: "静音通知" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("有未保存的更改")).toBeTruthy();

    fireEvent.click(screen.getByRole("link", { name: /管理 Webhook/ }));
    expect(await screen.findByText("放弃未保存的更改？")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/admin/notifications");
  });
});
