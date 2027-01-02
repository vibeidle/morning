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
import { clearTipForAlert } from "@/lib/notification-format";
import {
  DEFAULT_ALERT_CONFIG,
  type NotificationAlertConfigResp,
  type NotificationAlertsResp,
} from "@/lib/notifications";
import { chooseLocale } from "@/locales/locale-state";
import AdminAlertsPage from "@/pages/admin-alerts";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;

function renderAlertsPage({
  alertsResp,
  alertsPromise,
  alertsError,
  alertConfigResp,
  alertConfigPromise,
  alertConfigError,
}: {
  alertsResp?: NotificationAlertsResp;
  alertsPromise?: Promise<NotificationAlertsResp>;
  alertsError?: boolean;
  alertConfigResp?: NotificationAlertConfigResp;
  alertConfigPromise?: Promise<NotificationAlertConfigResp>;
  alertConfigError?: boolean;
} = {}) {
  const alerts: NotificationAlertsResp = alertsResp ?? {
    activeCount: 0,
    unacknowledgedCount: 0,
    items: [],
  };
  const alertConfig: NotificationAlertConfigResp = alertConfigResp ?? DEFAULT_ALERT_CONFIG;

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/notifications/alerts") {
      if (alertsPromise) return reply(await alertsPromise);
      if (alertsError) {
        return {
          error: { code: "unavailable", message: "service unavailable" },
          response: new Response(null, { status: 503 }),
        } as never;
      }
      return reply(alerts);
    }
    if (path === "/api/v1/notifications/alerts/config") {
      if (alertConfigPromise) return reply(await alertConfigPromise);
      if (alertConfigError) {
        return {
          error: { code: "unavailable", message: "config service unavailable" },
          response: new Response(null, { status: 503 }),
        } as never;
      }
      return reply(alertConfig);
    }
    return reply({ items: [], pagination: {} });
  });

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

  const root = createRootRoute({ component: AppLayout });
  const settings = createRoute({ getParentRoute: () => root, id: "settings", component: SettingsShell });
  const alertsRoute = createRoute({ getParentRoute: () => settings, path: "/admin/alerts", component: AdminAlertsPage });
  const notificationsRoute = createRoute({
    getParentRoute: () => settings,
    path: "/admin/notifications",
    component: () => <h1>Notifications Page</h1>,
  });
  const outboxRoute = createRoute({ getParentRoute: () => root, path: "/outbox", component: () => <h1>Outbox</h1> });
  const router = createRouter({
    routeTree: root.addChildren([settings.addChildren([alertsRoute, notificationsRoute]), outboxRoute]),
    history: createMemoryHistory({ initialEntries: ["/admin/alerts"] }),
  });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return { ...view, queryClient, router };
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
  chooseLocale("");
  localStorage.clear();
  vi.restoreAllMocks();
});

describe("AdminAlertsPage (C1)", () => {
  it("renders compact 52px empty status row, conditions section, and no sticky footer when clean", async () => {
    const { container } = renderAlertsPage();
    expect(await screen.findByText("没有活跃告警")).toBeTruthy();
    expect(screen.queryByText("当前运行正常")).toBeNull();
    expect(container.querySelector("[data-alerts-off]")).toBeNull();
    expect(container.querySelector("[data-alert-toolbar]")).toBeNull();
    expect(container.querySelector("[data-alert-note]")).toBeNull();

    const form = container.querySelector("form[data-conditions-form]") as HTMLElement;
    expect(form).not.toBeNull();
    expect(await screen.findByRole("switch", { name: "通道离线" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "规则连续失败" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "消息发送失败" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Webhook 丢包" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "重复提醒" })).toBeTruthy();
    expect(screen.getByLabelText("连续失败次数")).toBeTruthy();
    expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull();
    expect(within(form).getByRole("link", { name: "通知" }).getAttribute("href")).toBe("/admin/notifications");
  });

  it("shows disabled types summary strictly from saved 4 alert types (ignoring repeatReminders and draft)", async () => {
    const { container } = renderAlertsPage({
      alertConfigResp: {
        channelOffline: { enabled: false },
        automationFailures: { enabled: true, threshold: 3 },
        outboxFailed: { enabled: true },
        webhookDrop: { enabled: true },
        repeatReminders: false,
      },
    });
    expect(await screen.findByText("没有活跃告警")).toBeTruthy();
    expect(container.querySelector("[data-alerts-off]")?.textContent).toBe(" · 已关闭 1 类");

    fireEvent.click(screen.getByRole("switch", { name: "Webhook 丢包" }));
    expect(container.querySelector("[data-alerts-off]")?.textContent).toBe(" · 已关闭 1 类");

    cleanup();
    chooseLocale("en");
    const enView = renderAlertsPage({
      alertConfigResp: {
        channelOffline: { enabled: false },
        automationFailures: { enabled: false, threshold: 3 },
        outboxFailed: { enabled: true },
        webhookDrop: { enabled: true },
        repeatReminders: false,
      },
    });
    expect(await screen.findByText("No active alerts")).toBeTruthy();
    expect(enView.container.querySelector("[data-alerts-off]")?.textContent).toBe(" · 2 types off");
  });

  it("renders independent skeletons and independent error cards for alerts and alert conditions", async () => {
    let resolveAlerts!: (v: NotificationAlertsResp) => void;
    let resolveConfig!: (v: NotificationAlertConfigResp) => void;
    const pendingAlerts = new Promise<NotificationAlertsResp>((r) => { resolveAlerts = r; });
    const pendingConfig = new Promise<NotificationAlertConfigResp>((r) => { resolveConfig = r; });

    const { container } = renderAlertsPage({ alertsPromise: pendingAlerts, alertConfigPromise: pendingConfig });
    expect(await screen.findByRole("status", { name: "正在加载告警" })).toBeTruthy();
    expect(screen.getByRole("status", { name: "正在加载告警条件" })).toBeTruthy();
    expect(screen.queryByRole("switch", { name: "通道离线" })).toBeNull();

    resolveAlerts({ activeCount: 0, unacknowledgedCount: 0, items: [] });
    expect(await screen.findByText("没有活跃告警")).toBeTruthy();
    expect(container.querySelector("[data-alerts-off]")).toBeNull();

    resolveConfig({
      ...DEFAULT_ALERT_CONFIG,
      webhookDrop: { enabled: false },
    });
    expect(await screen.findByRole("switch", { name: "通道离线" })).toBeTruthy();
    expect(container.querySelector("[data-alerts-off]")?.textContent).toBe(" · 已关闭 1 类");
    cleanup();

    renderAlertsPage({ alertsError: true });
    expect(await screen.findByText("没能读取告警")).toBeTruthy();
    expect(screen.queryByText("没有活跃告警")).toBeNull();
    expect(await screen.findByRole("switch", { name: "通道离线" })).toBeTruthy();
    cleanup();

    const errView = renderAlertsPage({ alertConfigError: true });
    expect(await screen.findByText("没有活跃告警")).toBeTruthy();
    expect(errView.container.querySelector("[data-alerts-off]")).toBeNull();
    expect(await screen.findByText("没能读取告警条件")).toBeTruthy();
    expect(within(errView.container.querySelector("[data-conditions-error]") as HTMLElement).getByRole("button", { name: "重试" })).toBeTruthy();
  });

  it("hides threshold select when automationFailures is off, preserves value on re-enable, and inserts custom API thresholds", async () => {
    renderAlertsPage({
      alertConfigResp: {
        ...DEFAULT_ALERT_CONFIG,
        automationFailures: { enabled: true, threshold: 7 },
      },
    });
    const select = (await screen.findByLabelText("连续失败次数")) as HTMLSelectElement;
    expect(select.value).toBe("7");
    expect(Array.from(select.options).map((o) => o.value)).toEqual(["1", "2", "3", "5", "7", "10"]);
    expect(Array.from(select.options).map((o) => o.textContent)).toEqual(["1 次", "2 次", "3 次", "5 次", "7 次", "10 次"]);

    const autoSwitch = screen.getByRole("switch", { name: "规则连续失败" });
    fireEvent.click(autoSwitch);
    expect(screen.queryByLabelText("连续失败次数")).toBeNull();
    fireEvent.click(autoSwitch);
    expect(((await screen.findByLabelText("连续失败次数")) as HTMLSelectElement).value).toBe("7");
  });

  it("formats clearTipForAlert dynamically from saved threshold including singular n=1 and unknown loading state", () => {
    chooseLocale("zh-Hans");
    expect(clearTipForAlert("automation_failures", 5)).toBe("移除这条告警；再连续失败 5 次才会再次告警");
    expect(clearTipForAlert("automation_failures", 1)).toBe("移除这条告警；再失败 1 次就会再次告警");
    expect(clearTipForAlert("automation_failures", undefined)).toBe("移除这条告警；再连续失败达到设定次数才会再次告警");

    chooseLocale("en");
    expect(clearTipForAlert("automation_failures", 5)).toBe("Removes this alert. It returns after 5 more failures in a row.");
    expect(clearTipForAlert("automation_failures", 1)).toBe("Removes this alert. It returns after 1 more failure.");
    expect(clearTipForAlert("automation_failures", undefined)).toBe("Removes this alert. It returns after failing the set number of times in a row.");
  });

  it("preserves unsaved draft while acknowledging alerts, guards navigation, locks only conditions during save, handles save failure/success, and restores heading focus", async () => {
    const now = Date.now();
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({ dedupKey: "ops:channel_offline:ch_1", acknowledgedAt: new Date(now).toISOString() }));

    let resolvePut!: (v: unknown) => void;
    const putSpy = vi.spyOn(client, "PUT").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePut = resolve;
        }) as never,
    );

    const { container, router } = renderAlertsPage({
      alertsResp: {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [
          {
            dedupKey: "ops:channel_offline:ch_1",
            faultDomain: "channel:ch_1",
            kind: "channel_offline",
            sourceID: "ch_1",
            sourceName: "acme_support_bot",
            channelType: "telegram",
            title: "acme_support_bot is offline",
            occurrenceCount: 1,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 60_000).toISOString(),
            lastOccurredAt: new Date(now - 60_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      },
    });

    const select = (await screen.findByLabelText("连续失败次数")) as HTMLSelectElement;
    fireEvent.change(select, { target: { value: "5" } });

    const footer = container.querySelector("[data-settings-sticky-footer]") as HTMLElement;
    expect(footer).not.toBeNull();
    expect(within(footer).getByText("未保存的更改")).toBeTruthy();
    expect(within(footer).queryByRole("button", { name: "重置" })).toBeNull();

    const ackBtn = screen.getByRole("button", { name: /确认「acme_support_bot/ }) as HTMLButtonElement;
    fireEvent.click(ackBtn);
    await vi.waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack", {
        body: { dedupKey: "ops:channel_offline:ch_1", acknowledged: true },
      }),
    );
    expect(select.value).toBe("5");
    expect(container.querySelector("[data-settings-sticky-footer]")).not.toBeNull();

    const form = container.querySelector("form[data-conditions-form]") as HTMLElement;
    fireEvent.click(within(form).getByRole("link", { name: "通知" }));
    expect(await screen.findByText("放弃未保存的更改？")).toBeTruthy();
    expect(screen.getByText("告警条件的修改还没有保存。")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "继续编辑" }));
    expect(router.state.location.pathname).toBe("/admin/alerts");

    fireEvent.click(within(footer).getByRole("button", { name: "保存" }));
    await vi.waitFor(() => expect(putSpy).toHaveBeenCalledTimes(1));
    expect(select.disabled).toBe(true);
    expect((screen.getByRole("switch", { name: "通道离线" }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(footer).getByRole("button", { name: "取消" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /确认「acme_support_bot/ }) as HTMLButtonElement).disabled).toBe(false);

    resolvePut({
      error: { code: "unavailable", message: "服务暂时不可用（503）" },
      response: new Response(null, { status: 503 }),
    });
    expect(await screen.findByText(/告警条件未保存：服务暂时不可用（503）/)).toBeTruthy();
    expect(select.value).toBe("5");
    expect(select.disabled).toBe(false);

    const savedResp: NotificationAlertConfigResp = {
      ...DEFAULT_ALERT_CONFIG,
      automationFailures: { enabled: true, threshold: 5 },
    };
    putSpy.mockResolvedValueOnce(reply(savedResp));
    const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "");
    const saveBtn = within(container.querySelector("[data-settings-sticky-footer]") as HTMLElement).getByRole("button", { name: "保存" });
    saveBtn.focus();
    fireEvent.click(saveBtn);

    await vi.waitFor(() => expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull());
    expect(toastSuccess).toHaveBeenCalledWith("告警条件已保存");
    const heading = screen.getByRole("heading", { name: "告警条件" });
    expect(heading.getAttribute("tabindex")).toBe("-1");
    expect(document.activeElement).toBe(heading);

    fireEvent.change(select, { target: { value: "10" } });
    const cancelBtn = within(container.querySelector("[data-settings-sticky-footer]") as HTMLElement).getByRole("button", { name: "取消" });
    cancelBtn.focus();
    fireEvent.click(cancelBtn);
    await vi.waitFor(() => expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull());
    expect(select.value).toBe("5");
    expect(document.activeElement).toBe(heading);
  });

  it("renders structured Chinese/English alert rows, fault domains, suppressed outbox link, filter, ack, ack-all, and clear", async () => {
    const now = Date.now();
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({ acknowledgedCount: 2, deleted: true }));

    const alertsResp: NotificationAlertsResp = {
      activeCount: 3,
      unacknowledgedCount: 2,
      items: [
        {
          dedupKey: "ops:channel_offline:ch_tg01",
          faultDomain: "channel:ch_tg01",
          kind: "channel_offline",
          sourceID: "ch_tg01",
          sourceName: "acme_support_bot",
          channelType: "telegram",
          title: "acme_support_bot is offline",
          link: "/channels/ch_tg01/info",
          occurrenceCount: 1,
          suppressedCount: 3,
          firstTriggeredAt: new Date(now - 367 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 367 * 60_000).toISOString(),
          lastNotifiedAt: new Date(now - 5 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
        {
          dedupKey: "ops:automation_failures:tsk_7f2c",
          faultDomain: "automation:tsk_7f2c",
          kind: "automation_failures",
          sourceID: "tsk_7f2c",
          sourceName: "客户群退款分诊",
          title: "客户群退款分诊 failed 4 times in a row",
          link: "/automations/tsk_7f2c",
          occurrenceCount: 4,
          suppressedCount: 0,
          firstTriggeredAt: new Date(now - 60 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 2 * 60_000).toISOString(),
          lastNotifiedAt: new Date(now - 10 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
        {
          dedupKey: "ops:outbox_failed:ch_slack_eu",
          faultDomain: "channel:ch_slack_eu",
          kind: "outbox_failed",
          sourceID: "ch_slack_eu",
          sourceName: "Acme EU (prod)",
          channelType: "slack",
          title: "7 messages failed to send",
          link: "/outbox?status=failed&channelID=ch_slack_eu",
          occurrenceCount: 7,
          suppressedCount: 0,
          firstTriggeredAt: new Date(now - 45 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 3 * 60_000).toISOString(),
          acknowledgedAt: new Date(now - 20 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
      ],
    };

    const { container } = renderAlertsPage({ alertsResp });
    const list = await screen.findByRole("list", { name: "告警" });

    expect(within(list).getByText("acme_support_bot 通道持续离线")).toBeTruthy();
    expect(within(list).getByText("客户群退款分诊 规则连续失败 4 次")).toBeTruthy();
    expect(within(list).getByText("发件箱有 7 条发送失败")).toBeTruthy();
    expect(within(list).getByText("已抑制 3 条关联发件箱失败")).toBeTruthy();
    expect(within(list).getByText(/确认后仍有新增/)).toBeTruthy();

    const offlineRow = container.querySelector('[data-kind="channel_offline"]') as HTMLElement;
    expect(within(offlineRow).getByRole("button", { name: "查看通道「acme_support_bot 通道持续离线」" })).toBeTruthy();
    expect(offlineRow.querySelector('[data-alert-btn="clear"]')).toBeNull();
    expect(offlineRow.querySelector("[data-no-clear]")).not.toBeNull();

    const outboxRow = container.querySelector('[data-kind="outbox_failed"]') as HTMLElement;
    expect(within(outboxRow).getByRole("button", { name: /取消确认/ }).getAttribute("title")).toBe("重新标为未确认");

    const autoRow = container.querySelector('[data-kind="automation_failures"]') as HTMLElement;
    expect(autoRow.querySelector('[data-alert-btn="clear"]')).not.toBeNull();

    fireEvent.click(screen.getByRole("radio", { name: "未确认 (2)" }));
    expect(container.querySelectorAll("[data-alert-row]").length).toBe(2);

    fireEvent.click(screen.getByRole("radio", { name: "已确认 (1)" }));
    expect(container.querySelectorAll("[data-alert-row]").length).toBe(1);

    fireEvent.click(screen.getByRole("radio", { name: "全部 (3)" }));
    fireEvent.click(screen.getByRole("button", { name: "全部确认" }));
    await vi.waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack-all"),
    );

    const freshOfflineRow = container.querySelector('[data-kind="channel_offline"]') as HTMLElement;
    const freshAutoRow = container.querySelector('[data-kind="automation_failures"]') as HTMLElement;
    await vi.waitFor(() =>
      expect(
        (within(freshOfflineRow).getByRole("button", { name: /确认「acme_support_bot/ }) as HTMLButtonElement)
          .disabled,
      ).toBe(false),
    );
    fireEvent.click(within(freshOfflineRow).getByRole("button", { name: /确认「acme_support_bot/ }));
    await vi.waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack", {
        body: { dedupKey: "ops:channel_offline:ch_tg01", acknowledged: true },
      }),
    );

    await vi.waitFor(() =>
      expect(
        (within(freshAutoRow).getByRole("button", { name: /清除「客户群退款分诊/ }) as HTMLButtonElement)
          .disabled,
      ).toBe(false),
    );
    fireEvent.click(within(freshAutoRow).getByRole("button", { name: /清除「客户群退款分诊/ }));
    await vi.waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/clear", {
        body: { dedupKey: "ops:automation_failures:tsk_7f2c" },
      }),
    );

    cleanup();
    chooseLocale("en");
    renderAlertsPage({ alertsResp });
    const enList = await screen.findByRole("list", { name: "Alerts" });
    expect(within(enList).getByText("acme_support_bot is offline")).toBeTruthy();
    expect(within(enList).getByText("客户群退款分诊 failed 4 times in a row")).toBeTruthy();
    expect(within(enList).getByText("7 messages failed to send")).toBeTruthy();
    expect(within(enList).getByText("3 related outbox failures suppressed")).toBeTruthy();
    expect(await screen.findByRole("heading", { name: "Alert conditions" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Channel offline" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Repeated rule failures" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Failed messages" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Webhook drops" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Repeat reminders" })).toBeTruthy();
    expect(screen.getByLabelText("Failures in a row")).toBeTruthy();
  });

  it("shows already-resolved toast on 404 from ack and preserves list on background refresh failure", async () => {
    const infoToast = vi.spyOn(toast, "info").mockImplementation(() => "");
    vi.spyOn(client, "POST").mockResolvedValueOnce({
      error: { code: "not_found", message: "not found" },
      response: new Response(null, { status: 404 }),
    } as never);

    let failRefresh = false;
    const { container, queryClient } = renderAlertsPage({
      alertsResp: {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [
          {
            dedupKey: "ops:channel_offline:ch_1",
            faultDomain: "channel:ch_1",
            kind: "channel_offline",
            sourceID: "ch_1",
            sourceName: "bot_1",
            channelType: "telegram",
            title: "bot_1 is offline",
            occurrenceCount: 1,
            suppressedCount: 0,
            firstTriggeredAt: new Date().toISOString(),
            lastOccurredAt: new Date().toISOString(),
            updatedAt: new Date().toISOString(),
          },
        ],
      },
    });

    const baseGet = vi.mocked(client.GET).getMockImplementation() as (path: string) => Promise<unknown>;
    vi.mocked(client.GET).mockImplementation(async (path: string) => {
      if (path === "/api/v1/notifications/alerts" && failRefresh) {
        return {
          error: { code: "unavailable", message: "503" },
          response: new Response(null, { status: 503 }),
        } as never;
      }
      return (await baseGet(path)) as never;
    });

    const ackBtn = await screen.findByRole("button", { name: /确认「bot_1/ });
    fireEvent.click(ackBtn);
    await vi.waitFor(() => expect(infoToast).toHaveBeenCalledWith("告警已恢复"));

    failRefresh = true;
    await queryClient.refetchQueries({ queryKey: ["notifications", "alerts"] });
    await vi.waitFor(() =>
      expect(container.querySelector("[data-alerts-refresh-error]")).not.toBeNull(),
    );
    expect(screen.getByText("bot_1 通道持续离线")).toBeTruthy();
  });

  it("cancels stale in-flight alert config GET on save so late responses cannot overwrite freshly saved threshold", async () => {
    let staleResolve!: (v: NotificationAlertConfigResp) => void;
    let refetchCount = 0;

    const { queryClient } = renderAlertsPage();
    const select = (await screen.findByLabelText("连续失败次数")) as HTMLSelectElement;
    expect(select.value).toBe("3");

    const baseGet = vi.mocked(client.GET).getMockImplementation() as (path: string) => Promise<unknown>;
    vi.mocked(client.GET).mockImplementation(async (path: string) => {
      if (path === "/api/v1/notifications/alerts/config") {
        refetchCount++;
        if (refetchCount === 1) {
          return reply(
            await new Promise<NotificationAlertConfigResp>((resolve) => {
              staleResolve = resolve;
            }),
          );
        }
      }
      return (await baseGet(path)) as never;
    });

    const staleRefetch = queryClient.refetchQueries({ queryKey: ["notifications", "alertConfig"] });
    await vi.waitFor(() => expect(refetchCount).toBe(1));

    const putBodies: unknown[] = [];
    vi.spyOn(client, "PUT").mockImplementation(async (_path: string, opts?: { body?: unknown }) => {
      putBodies.push(opts?.body);
      return reply(opts?.body);
    });

    fireEvent.change(select, { target: { value: "5" } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await vi.waitFor(() => expect(putBodies).toHaveLength(1));
    await vi.waitFor(() => expect(select.value).toBe("5"));

    staleResolve({ ...DEFAULT_ALERT_CONFIG, automationFailures: { enabled: true, threshold: 3 } });
    await staleRefetch;
    await vi.waitFor(() =>
      expect(queryClient.getQueryData(["notifications", "alertConfig"])).toMatchObject({
        automationFailures: { enabled: true, threshold: 5 },
      }),
    );

    expect(select.value).toBe("5");

    fireEvent.click(screen.getByRole("switch", { name: "重复提醒" }));
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await vi.waitFor(() => expect(putBodies).toHaveLength(2));

    expect(putBodies[0]).toMatchObject({
      automationFailures: { enabled: true, threshold: 5 },
      repeatReminders: true,
    });
    expect(putBodies[1]).toMatchObject({
      automationFailures: { enabled: true, threshold: 5 },
      repeatReminders: false,
    });
  });
});
