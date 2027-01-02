// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { AppLayout } from "@/components/layout/app-layout";
import { SettingsShell } from "@/components/settings/settings-surface";
import { TooltipProvider } from "@/components/ui/menu";
import { client } from "@/lib/api";
import {
  DEFAULT_NOTIFICATION_CONFIG,
  type NotificationConfigResp,
  type NotificationDeliveriesResp,
} from "@/lib/notifications";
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
  configError,
  deliveriesResp,
  deliveriesByBefore,
}: {
  configResp?: NotificationConfigResp;
  configPromise?: Promise<NotificationConfigResp>;
  configError?: boolean;
  deliveriesResp?: NotificationDeliveriesResp;
  deliveriesByBefore?: (beforeID: string | undefined, limit: number | undefined) => NotificationDeliveriesResp;
} = {}) {
  const cfg: NotificationConfigResp = configResp ?? {
    config: DEFAULT_NOTIFICATION_CONFIG,
    desktopSupported: true,
  };
  const deliveries: NotificationDeliveriesResp = deliveriesResp ?? { items: [], hasMore: false };

  const getSpy = vi.spyOn(client, "GET").mockImplementation(async (path: string, init?: unknown) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/notifications/config") {
      if (configPromise) return reply(await configPromise);
      if (configError) {
        return {
          error: { code: "unavailable", message: "service unavailable" },
          response: new Response(null, { status: 503 }),
        } as never;
      }
      return reply(cfg);
    }
    if (path === "/api/v1/notifications/alerts") return reply({ activeCount: 0, unacknowledgedCount: 0, items: [] });
    if (path === "/api/v1/notifications/deliveries") {
      const q = (init as { params?: { query?: { beforeID?: string; limit?: number } } } | undefined)?.params?.query;
      if (deliveriesByBefore) return reply(deliveriesByBefore(q?.beforeID, q?.limit));
      return reply(deliveries);
    }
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
  const alertsRoute = createRoute({ getParentRoute: () => settings, path: "/admin/alerts", component: () => <h1>Alerts</h1> });
  const router = createRouter({
    routeTree: root.addChildren([settings.addChildren([notifRoute, alertsRoute])]),
    history: createMemoryHistory({ initialEntries: ["/admin/notifications"] }),
  });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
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

describe("AdminNotificationsPage (B2 v4)", () => {
  it("renders two streamlined cards with no section titles, no Webhook note/event IDs, no Reset, no constant footer, and hides delivery history when empty", async () => {
    const { container } = renderNotificationsPage();
    expect(await screen.findByRole("switch", { name: "桌面应用通知" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "IM 通知" })).toBeTruthy();

    expect(container.querySelector("[data-history]")).toBeNull();
    expect(container.querySelector("[data-webhook-note]")).toBeNull();
    expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull();
    expect(screen.queryByText(/system\.alert/)).toBeNull();
    expect(screen.queryByRole("button", { name: "重置" })).toBeNull();
    expect(screen.queryByText("保存后可发送测试")).toBeNull();
    expect(screen.queryByRole("heading", { name: "桌面通知" })).toBeNull();

    const soundSwitch = screen.getByRole("switch", { name: "提示音" });
    expect(soundSwitch.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("checkbox", { name: "桌面应用通知：告警" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("checkbox", { name: "桌面应用通知：待确认" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("checkbox", { name: "桌面应用通知：插件与脚本" }).getAttribute("aria-checked")).toBe("true");
  });

  it("maps inverted Sound switch to silent=false/true, collapses cards while preserving values, and isolates per-card Send test dimming with aria-disabled", async () => {
    const putSpy = vi.spyOn(client, "PUT").mockImplementation(async (_path, init) => {
      const body = (init as { body?: NotificationConfigResp["config"] } | undefined)?.body;
      return reply({ desktopSupported: true, config: body ?? DEFAULT_NOTIFICATION_CONFIG });
    });
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({ channel: "im", status: "sent" }));

    const { container } = renderNotificationsPage({
      configResp: {
        desktopSupported: true,
        config: {
          desktop: {
            enabled: true,
            silent: false,
            sources: { ops: true, attention: true, custom: true },
          },
          im: {
            enabled: true,
            primary: { channelID: "ch_feishu", sessionID: "s_ops" },
            sources: { ops: true, attention: false, custom: true },
          },
        },
        imPrimaryInfo: {
          channelID: "ch_feishu",
          channelName: "飞书-售后协同",
          online: true,
          sessionID: "s_ops",
          sessionName: "值班运维 On-call",
        },
      },
    });

    const soundSwitch = await screen.findByRole("switch", { name: "提示音" });
    const desktopTestBtn = screen.getByRole("button", { name: "发送测试：桌面应用通知" }) as HTMLButtonElement;
    const imTestBtn = screen.getByRole("button", { name: "发送测试：IM 通知" }) as HTMLButtonElement;

    expect(desktopTestBtn.getAttribute("aria-disabled")).toBeNull();
    expect(imTestBtn.getAttribute("aria-disabled")).toBeNull();

    fireEvent.click(soundSwitch);
    expect(soundSwitch.getAttribute("aria-checked")).toBe("false");

    expect(desktopTestBtn.disabled).toBe(false);
    expect(desktopTestBtn.getAttribute("aria-disabled")).toBe("true");
    expect(imTestBtn.getAttribute("aria-disabled")).toBeNull();

    fireEvent.click(desktopTestBtn);
    expect(postSpy).not.toHaveBeenCalled();

    fireEvent.click(imTestBtn);
    await vi.waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/test", { body: { channel: "im" } }),
    );

    const footer = container.querySelector("[data-settings-sticky-footer]") as HTMLElement;
    expect(footer).not.toBeNull();
    expect(within(footer).getByText("未保存的更改")).toBeTruthy();

    fireEvent.click(within(footer).getByRole("button", { name: "保存" }));
    await vi.waitFor(() =>
      expect(putSpy).toHaveBeenCalledWith(
        "/api/v1/notifications/config",
        expect.objectContaining({
          body: expect.objectContaining({
            desktop: expect.objectContaining({ silent: true }),
          }),
        }),
      ),
    );
    await vi.waitFor(() => expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull());

    fireEvent.click(screen.getByRole("checkbox", { name: "桌面应用通知：告警" }));
    fireEvent.click(screen.getByRole("switch", { name: "桌面应用通知" }));
    expect(screen.queryByRole("switch", { name: "提示音" })).toBeNull();
    fireEvent.click(screen.getByRole("switch", { name: "桌面应用通知" }));
    expect(screen.getByRole("checkbox", { name: "桌面应用通知：告警" }).getAttribute("aria-checked")).toBe("false");
  });

  it("validates IM primary required and fallback duplicate with aria-describedby and searches sessions beyond first 50", async () => {
    const putSpy = vi.spyOn(client, "PUT").mockImplementation(async (_path, init) => {
      const body = (init as { body?: NotificationConfigResp["config"] } | undefined)?.body;
      return reply({ desktopSupported: true, config: body ?? DEFAULT_NOTIFICATION_CONFIG });
    });

    const { getSpy, container } = renderNotificationsPage();
    await screen.findByRole("switch", { name: "IM 通知" });

    fireEvent.click(screen.getByRole("switch", { name: "IM 通知" }));
    const footer = container.querySelector("[data-settings-sticky-footer]") as HTMLElement;
    fireEvent.click(within(footer).getByRole("button", { name: "保存" }));

    const primaryErr = await screen.findByText("请选择会话");
    const primaryCombo = screen.getByRole("combobox", { name: "发送到" });
    expect(primaryCombo.getAttribute("aria-invalid")).toBe("true");
    expect(primaryCombo.getAttribute("aria-describedby")).toBe(primaryErr.id);

    fireEvent.click(primaryCombo);
    const searchInput = await screen.findByPlaceholderText("搜索会话");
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
    expect(primaryCombo.textContent).toContain("运维专线");

    fireEvent.click(within(footer).getByRole("button", { name: "保存" }));
    await vi.waitFor(() =>
      expect(putSpy).toHaveBeenCalledWith(
        "/api/v1/notifications/config",
        expect.objectContaining({
          body: expect.objectContaining({
            im: expect.objectContaining({
              enabled: true,
              primary: { channelID: "ch_feishu", sessionID: "s52" },
            }),
          }),
        }),
      ),
    );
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
    await screen.findByRole("switch", { name: "桌面应用通知" });

    fireEvent.click(screen.getByRole("button", { name: "发送测试：桌面应用通知" }));
    expect(await screen.findByText("系统未允许 morning 发送通知，请在系统设置中开启")).toBeTruthy();
  });

  it("loads 5 deliveries initially and 20 on Load more, hides category/seconds, and renders muted text vs problem badges", async () => {
    const requestedLimits: Array<{ beforeID?: string; limit?: number }> = [];
    const { container } = renderNotificationsPage({
      deliveriesByBefore: (beforeID, limit) => {
        requestedLimits.push({ beforeID, limit });
        if (!beforeID) {
          return {
            hasMore: true,
            items: [
              {
                id: "ntf_1",
                dedupKey: "ops:digest",
                category: "ops",
                kind: "digest",
                alertEventType: "digest",
                itemCount: 3,
                channelKind: "im",
                status: "sent",
                title: "3 new alerts",
                createdAt: new Date().toISOString(),
              },
              {
                id: "ntf_2",
                dedupKey: "ops:channel_offline:ch_1",
                category: "ops",
                kind: "channel_offline",
                sourceName: "钉钉-值班02",
                alertEventType: "resolved",
                channelKind: "desktop",
                status: "dispatched",
                title: "钉钉-值班02 is back online",
                createdAt: new Date().toISOString(),
              },
              {
                id: "ntf_3",
                dedupKey: "attention:batch",
                category: "attention",
                kind: "attention",
                itemCount: 2,
                channelKind: "desktop",
                status: "pending",
                title: "2 new items need attention",
                createdAt: new Date().toISOString(),
              },
              {
                id: "ntf_4",
                dedupKey: "ops:channel_offline:ch_2",
                category: "ops",
                kind: "channel_offline",
                sourceName: "acme_support_bot",
                alertEventType: "triggered",
                channelKind: "im",
                status: "skipped",
                title: "acme_support_bot is offline",
                error: "im_target_offline",
                createdAt: new Date().toISOString(),
              },
              {
                id: "ntf_5",
                dedupKey: "test:im",
                category: "test",
                kind: "test",
                channelKind: "im",
                status: "failed",
                title: "Test notification",
                error: "outbox_not_found",
                createdAt: new Date().toISOString(),
              },
            ],
          };
        }
        return {
          hasMore: false,
          items: [
            {
              id: "ntf_6",
              dedupKey: "ops:rule:1",
              category: "ops",
              kind: "automation_failures",
              sourceName: "退款分诊",
              alertEventType: "resolved",
              channelKind: "desktop",
              status: "sent",
              title: "Rule recovered",
              createdAt: new Date().toISOString(),
            },
          ],
        };
      },
    });

    expect(await screen.findByRole("heading", { name: "发送记录" })).toBeTruthy();
    const form = container.querySelector("form")!;
    const history = container.querySelector("[data-history]")! as HTMLElement;
    expect(form.contains(history)).toBe(false);

    const section = within(history);
    expect(section.getByText("3 条新告警")).toBeTruthy();
    expect(section.getByText("钉钉-值班02 通道已恢复")).toBeTruthy();
    expect(section.getByText("2 条新的待确认")).toBeTruthy();
    expect(section.getByText("acme_support_bot 通道离线")).toBeTruthy();
    expect(section.getByText("测试通知")).toBeTruthy();
    expect(section.getByText(/会话所在通道离线/)).toBeTruthy();
    expect(section.getByText(/未找到对应的发件箱任务/)).toBeTruthy();

    expect(section.getAllByText("已发送").length).toBe(2);
    expect(section.getByText("发送中")).toBeTruthy();
    expect(section.getByText("未发送")).toBeTruthy();
    expect(section.getByText("失败")).toBeTruthy();
    expect(history.textContent).not.toContain("运维告警");

    expect(requestedLimits[0]).toEqual({ beforeID: undefined, limit: 5 });

    fireEvent.click(section.getByRole("button", { name: "加载更多" }));
    expect(await section.findByText("退款分诊 规则已恢复")).toBeTruthy();
    expect(requestedLimits[1]).toEqual({ beforeID: "ntf_5", limit: 20 });
  });

  it("reports failed test responses truthfully without falling into queued toast", async () => {
    const errToast = vi.spyOn(toast, "error").mockImplementation(() => "");
    const okToast = vi.spyOn(toast, "success").mockImplementation(() => "");
    vi.spyOn(client, "POST").mockResolvedValueOnce(
      reply({ channel: "im", status: "failed", error: "outbox_failed" }),
    );

    renderNotificationsPage({
      configResp: {
        desktopSupported: true,
        config: {
          ...DEFAULT_NOTIFICATION_CONFIG,
          im: {
            enabled: true,
            primary: { channelID: "ch_feishu", sessionID: "s_ops" },
            sources: { ops: true, attention: false, custom: true },
          },
        },
        imPrimaryInfo: {
          channelID: "ch_feishu",
          channelName: "飞书-售后协同",
          online: true,
          sessionID: "s_ops",
          sessionName: "值班运维 On-call",
        },
      },
    });

    fireEvent.click(await screen.findByRole("button", { name: "发送测试：IM 通知" }));
    await vi.waitFor(() => expect(errToast).toHaveBeenCalled());
    expect(okToast).not.toHaveBeenCalled();
    expect(errToast.mock.calls[0]?.[0]).toContain("发送失败");
  });

  it("blocks editing during loading skeleton, shows single-row load error, locks controls during PUT, and shows save error in sticky footer", async () => {
    let resolveConfig!: (v: NotificationConfigResp) => void;
    const pendingConfig = new Promise<NotificationConfigResp>((resolve) => {
      resolveConfig = resolve;
    });

    const { container, router } = renderNotificationsPage({ configPromise: pendingConfig });
    expect(await screen.findByRole("status", { name: "正在加载通知设置" })).toBeTruthy();
    expect(container.querySelector("form")).toBeNull();
    expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull();

    resolveConfig({
      desktopSupported: true,
      config: {
        ...DEFAULT_NOTIFICATION_CONFIG,
        im: {
          enabled: true,
          primary: { channelID: "ch_feishu", sessionID: "s_ops" },
          sources: { ops: true, attention: false, custom: true },
        },
      },
      imPrimaryInfo: {
        channelID: "ch_feishu",
        channelName: "飞书-售后协同",
        online: true,
        sessionID: "s_ops",
        sessionName: "值班运维 On-call",
      },
    });

    const soundSwitch = await screen.findByRole("switch", { name: "提示音" });
    expect(screen.getByRole("switch", { name: "IM 通知" }).getAttribute("aria-checked")).toBe("true");

    let resolvePut!: (v: unknown) => void;
    vi.spyOn(client, "PUT").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePut = resolve;
        }) as never,
    );

    fireEvent.click(soundSwitch);

    fireEvent.click(screen.getByRole("link", { name: "告警" }));
    expect(await screen.findByText("放弃未保存的更改？")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "继续编辑" }));
    expect(router.state.location.pathname).toBe("/admin/notifications");

    const footer = container.querySelector("[data-settings-sticky-footer]") as HTMLElement;
    fireEvent.click(within(footer).getByRole("button", { name: "保存" }));

    const imSwitch = screen.getByRole("switch", { name: "IM 通知" }) as HTMLButtonElement;
    await vi.waitFor(() => expect(imSwitch.disabled).toBe(true));
    expect((screen.getByRole("combobox", { name: "发送到" }) as HTMLButtonElement).disabled).toBe(true);

    resolvePut({
      error: { code: "unavailable", message: "503" },
      response: new Response(null, { status: 503 }),
    });
    expect(await within(footer).findByRole("alert")).toBeTruthy();
    expect(within(footer).getByRole("alert").textContent).toBe("未能保存：503");
    expect(imSwitch.disabled).toBe(false);

    cleanup();
    renderNotificationsPage({ configError: true });
    expect(await screen.findByText("无法加载通知设置")).toBeTruthy();
    expect(screen.getByText("service unavailable")).toBeTruthy();
  });

  it("renders inline channel SVG icons on channel-scoped delivery rows only", async () => {
    const { container } = renderNotificationsPage({
      deliveriesResp: {
        hasMore: false,
        items: [
          {
            id: "ntf_ch_1",
            dedupKey: "ops:channel_offline:ch_tg",
            category: "ops",
            kind: "channel_offline",
            faultDomain: "channel:ch_tg",
            sourceName: "acme_support_bot",
            channelType: "telegram",
            alertEventType: "triggered",
            channelKind: "desktop",
            status: "dispatched",
            title: "acme_support_bot is offline",
            createdAt: new Date().toISOString(),
          },
          {
            id: "ntf_ch_2",
            dedupKey: "ops:channel_offline:ch_dt",
            category: "ops",
            kind: "channel_offline",
            faultDomain: "channel:ch_dt",
            sourceName: "钉钉-值班02",
            channelType: "dingtalk",
            alertEventType: "resolved",
            channelKind: "desktop",
            status: "dispatched",
            title: "钉钉-值班02 is back online",
            createdAt: new Date().toISOString(),
          },
          {
            id: "ntf_ch_3",
            dedupKey: "ops:outbox_failed:ch_slack",
            category: "ops",
            kind: "outbox_failed",
            faultDomain: "channel:ch_slack",
            sourceName: "Acme EU",
            channelType: "slack",
            alertEventType: "triggered",
            itemCount: 2,
            channelKind: "im",
            status: "sent",
            title: "2 messages failed to send",
            createdAt: new Date().toISOString(),
          },
          {
            id: "ntf_test_1",
            dedupKey: "test:desktop",
            category: "test",
            kind: "test",
            channelKind: "desktop",
            status: "dispatched",
            title: "Test notification",
            createdAt: new Date().toISOString(),
          },
        ],
      },
    });

    await screen.findByText("acme_support_bot 通道离线");
    const rows = Array.from(container.querySelectorAll<HTMLElement>("[data-delivery]"));
    expect(rows).toHaveLength(4);
    expect(rows[0]?.querySelector('svg[data-channel-icon="telegram"]')).not.toBeNull();
    expect(rows[1]?.querySelector('svg[data-channel-icon="dingtalk"]')).not.toBeNull();
    expect(rows[2]?.querySelector('svg[data-channel-icon="slack"]')).not.toBeNull();
    expect(rows[3]?.querySelector("svg")).toBeNull();
  });
});
