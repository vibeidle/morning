// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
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
  channelsResp,
}: {
  alertsResp?: NotificationAlertsResp;
  alertsPromise?: Promise<NotificationAlertsResp>;
  alertsError?: boolean;
  alertConfigResp?: NotificationAlertConfigResp;
  alertConfigPromise?: Promise<NotificationAlertConfigResp>;
  alertConfigError?: boolean;
  channelsResp?: unknown[];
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
    if (path === "/api/v1/channels") {
      return reply({ items: channelsResp ?? [], pagination: {} });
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
  vi.useRealTimers();
  cleanup();
  chooseLocale("");
  localStorage.clear();
  vi.restoreAllMocks();
});

describe("AdminAlertsPage (C1 v4)", () => {
  it("renders compact 52px empty status row, streamlined conditions with only channelOffline description, and no sticky footer when clean", async () => {
    const { container } = renderAlertsPage();
    expect(await screen.findByText("没有告警")).toBeTruthy();
    expect(container.querySelector("[data-alerts-off]")).toBeNull();
    expect(container.querySelector("[data-alert-toolbar]")).toBeNull();
    expect(container.querySelector("[data-alert-note]")).toBeNull();
    expect(screen.queryByRole("button", { name: "全部确认" })).toBeNull();

    const form = container.querySelector("form[data-conditions-form]") as HTMLElement;
    expect(form).not.toBeNull();
    expect(form.getAttribute("id")).toBe("alert-conditions");
    expect(await screen.findByRole("switch", { name: "通道离线" })).toBeTruthy();
    expect(screen.getByText("离线超过 5 分钟")).toBeTruthy();
    expect(screen.getByRole("switch", { name: "规则连续失败" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "消息发送失败" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Webhook 丢弃事件" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "未查看时重复提醒" })).toBeTruthy();
    expect(screen.getByLabelText("连续失败次数")).toBeTruthy();
    expect(within(form).queryByRole("link")).toBeNull();
    expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull();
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
    expect(await screen.findByText("没有告警")).toBeTruthy();
    expect(container.querySelector("[data-alerts-off]")?.textContent).toBe(" · 已关闭 1 类");

    fireEvent.click(screen.getByRole("switch", { name: "Webhook 丢弃事件" }));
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
    expect(await screen.findByText("No alerts")).toBeTruthy();
    expect(enView.container.querySelector("[data-alerts-off]")?.textContent).toBe(" · 2 types off");
  });

  it("renders independent skeletons and compact single-row error cards without collapsible details", async () => {
    let resolveAlerts!: (v: NotificationAlertsResp) => void;
    let resolveConfig!: (v: NotificationAlertConfigResp) => void;
    const pendingAlerts = new Promise<NotificationAlertsResp>((r) => { resolveAlerts = r; });
    const pendingConfig = new Promise<NotificationAlertConfigResp>((r) => { resolveConfig = r; });

    const { container } = renderAlertsPage({ alertsPromise: pendingAlerts, alertConfigPromise: pendingConfig });
    expect(await screen.findByRole("status", { name: "正在加载告警" })).toBeTruthy();
    expect(screen.getByRole("status", { name: "正在加载告警条件" })).toBeTruthy();
    expect(screen.queryByRole("switch", { name: "通道离线" })).toBeNull();

    resolveAlerts({ activeCount: 0, unacknowledgedCount: 0, items: [] });
    expect(await screen.findByText("没有告警")).toBeTruthy();
    expect(container.querySelector("[data-alerts-off]")).toBeNull();

    resolveConfig({
      ...DEFAULT_ALERT_CONFIG,
      webhookDrop: { enabled: false },
    });
    expect(await screen.findByRole("switch", { name: "通道离线" })).toBeTruthy();
    expect(container.querySelector("[data-alerts-off]")?.textContent).toBe(" · 已关闭 1 类");
    cleanup();

    const alertsErrView = renderAlertsPage({ alertsError: true });
    expect(await screen.findByText("无法加载告警")).toBeTruthy();
    expect(screen.getByText("service unavailable")).toBeTruthy();
    expect(alertsErrView.container.querySelector("details")).toBeNull();
    expect(screen.queryByText("没有告警")).toBeNull();
    expect(await screen.findByRole("switch", { name: "通道离线" })).toBeTruthy();
    cleanup();

    const errView = renderAlertsPage({ alertConfigError: true });
    expect(await screen.findByText("没有告警")).toBeTruthy();
    expect(errView.container.querySelector("[data-alerts-off]")).toBeNull();
    expect(await screen.findByText("无法加载告警条件")).toBeTruthy();
    expect(errView.container.querySelector("details")).toBeNull();
    expect(
      within(errView.container.querySelector("[data-conditions-error]") as HTMLElement).getByRole("button", {
        name: "重试",
      }),
    ).toBeTruthy();
  });

  it("renders inline threshold select inside automationFailures row, hides and preserves value when off, and inserts custom API thresholds", async () => {
    const { container } = renderAlertsPage({
      alertConfigResp: {
        ...DEFAULT_ALERT_CONFIG,
        automationFailures: { enabled: true, threshold: 7 },
      },
    });
    const select = (await screen.findByLabelText("连续失败次数")) as HTMLSelectElement;
    const autoRow = container.querySelector('[data-cond="automationFailures"]') as HTMLElement;
    expect(autoRow.contains(select)).toBe(true);
    expect(select.value).toBe("7");
    expect(select.className).toContain("w-[88px]");
    expect(Array.from(select.options).map((o) => o.value)).toEqual(["1", "2", "3", "5", "7", "10"]);
    expect(Array.from(select.options).map((o) => o.textContent)).toEqual(["1 次", "2 次", "3 次", "5 次", "7 次", "10 次"]);

    const autoSwitch = within(autoRow).getByRole("switch", { name: "规则连续失败" });
    fireEvent.click(autoSwitch);
    expect(within(autoRow).queryByLabelText("连续失败次数")).toBeNull();
    fireEvent.click(autoSwitch);
    expect(((await within(autoRow).findByLabelText("连续失败次数")) as HTMLSelectElement).value).toBe("7");

    cleanup();
    chooseLocale("en");
    renderAlertsPage({
      alertConfigResp: {
        ...DEFAULT_ALERT_CONFIG,
        automationFailures: { enabled: true, threshold: 3 },
      },
    });
    const enSelect = (await screen.findByLabelText("Failures in a row")) as HTMLSelectElement;
    expect(enSelect.className).toContain("w-[104px]");
    expect(Array.from(enSelect.options).map((o) => o.textContent)).toEqual([
      "1 time",
      "2 times",
      "3 times",
      "5 times",
      "10 times",
    ]);
  });

  it("formats clearTipForAlert dynamically from saved threshold including singular n=1 and unknown loading state", () => {
    chooseLocale("zh-Hans");
    expect(clearTipForAlert("automation_failures", 5)).toBe("再次连续失败 5 次时告警");
    expect(clearTipForAlert("automation_failures", 1)).toBe("再次失败时告警");
    expect(clearTipForAlert("automation_failures", undefined)).toBe("再次连续失败达到设定次数时告警");
    expect(clearTipForAlert("outbox_failed")).toBe("有新的失败时再次告警");
    expect(clearTipForAlert("webhook_drop")).toBe("有新的丢弃时再次告警");

    chooseLocale("en");
    expect(clearTipForAlert("automation_failures", 5)).toBe("Alerts again after 5 more failures in a row");
    expect(clearTipForAlert("automation_failures", 1)).toBe("Alerts again after the next failure");
    expect(clearTipForAlert("automation_failures", undefined)).toBe(
      "Alerts again after failing the set number of times in a row",
    );
    expect(clearTipForAlert("outbox_failed")).toBe("Alerts again if another message fails");
    expect(clearTipForAlert("webhook_drop")).toBe("Alerts again if more events are dropped");
  });

  it("renders streamlined v4 alert rows sorted by firstTriggeredAt DESC with inline offline failed link, no filter/ack/note/placeholder, and silent clear", async () => {
    const now = Date.now();
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({ deleted: true }));
    const successToast = vi.spyOn(toast, "success").mockImplementation(() => "");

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
          firstTriggeredAt: new Date(now - 10 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 2 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
        {
          dedupKey: "ops:outbox_failed:ch_slack_eu",
          faultDomain: "channel:ch_slack_eu",
          kind: "outbox_failed",
          sourceID: "ch_slack_eu",
          sourceName: "Acme EU (prod)",
          channelType: "slack",
          title: "3 messages failed to send",
          link: "/outbox?status=failed&channelID=ch_slack_eu",
          occurrenceCount: 3,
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

    expect(container.querySelector("[data-alert-toolbar]")).toBeNull();
    expect(container.querySelector("[data-alert-note]")).toBeNull();
    expect(container.querySelector("[data-no-clear]")).toBeNull();
    expect(container.querySelector("[data-fault-domain]")).toBeNull();
    expect(screen.queryByRole("button", { name: /确认/ })).toBeNull();
    expect(screen.queryByText("已确认")).toBeNull();

    const rows = Array.from(container.querySelectorAll<HTMLElement>("[data-alert-row]"));
    expect(rows.map((r) => r.getAttribute("data-kind"))).toEqual([
      "automation_failures",
      "outbox_failed",
      "channel_offline",
    ]);
    for (const row of rows) {
      expect(row.querySelector("svg.text-destructive")).not.toBeNull();
    }

    expect(within(list).getByText("客户群退款分诊 规则连续失败 4 次")).toBeTruthy();
    expect(within(list).getByText("Acme EU (prod) 有 3 条消息发送失败")).toBeTruthy();
    expect(within(list).getByText("acme_support_bot 通道离线")).toBeTruthy();

    const offlineRow = container.querySelector('[data-kind="channel_offline"]') as HTMLElement;
    const failedLink = offlineRow.querySelector("a[data-alert-failed]") as HTMLAnchorElement;
    expect(failedLink.textContent).toBe("3 条消息发送失败");
    expect(failedLink.getAttribute("href")).toBe("/outbox?status=failed&channelID=ch_tg01");
    expect(offlineRow.querySelector('[data-alert-btn="clear"]')).toBeNull();
    expect(
      within(offlineRow).getByRole("button", { name: "查看「acme_support_bot 通道离线」" }),
    ).toBeTruthy();

    const autoRow = container.querySelector('[data-kind="automation_failures"]') as HTMLElement;
    const autoButtons = Array.from(autoRow.querySelectorAll("button")).map((b) => b.getAttribute("data-alert-btn"));
    expect(autoButtons).toEqual(["clear", "view"]);

    fireEvent.click(within(autoRow).getByRole("button", { name: "清除「客户群退款分诊 规则连续失败 4 次」" }));
    await vi.waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/clear", {
        body: { dedupKey: "ops:automation_failures:tsk_7f2c" },
      }),
    );
    expect(successToast).not.toHaveBeenCalled();

    cleanup();
    chooseLocale("en");
    renderAlertsPage({ alertsResp });
    const enList = await screen.findByRole("list", { name: "Alerts" });
    expect(within(enList).getByText("Channel acme_support_bot is offline")).toBeTruthy();
    expect(within(enList).getByText("Rule 客户群退款分诊 failed 4 times in a row")).toBeTruthy();
    expect(within(enList).getByText("3 messages to Acme EU (prod) failed")).toBeTruthy();
    expect(within(enList).getByText("3 messages failed")).toBeTruthy();
    expect(await screen.findByRole("heading", { name: "Alert conditions" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Dropped webhook events" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Repeat reminders until viewed" })).toBeTruthy();
  });

  it("auto-marks only rendered unseen alerts after 1s visible & focused without touching other alerts, and cancels on blur/hidden", async () => {
    vi.useFakeTimers();
    const now = Date.now();
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({}));
    let focused = true;
    vi.spyOn(document, "hasFocus").mockImplementation(() => focused);
    let visibility: DocumentVisibilityState = "visible";
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => visibility,
    });

    renderAlertsPage({
      alertsResp: {
        activeCount: 2,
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
          {
            dedupKey: "ops:outbox_failed:ch_2",
            faultDomain: "channel:ch_2",
            kind: "outbox_failed",
            sourceID: "ch_2",
            sourceName: "Acme EU",
            title: "2 messages failed",
            occurrenceCount: 2,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 30_000).toISOString(),
            lastOccurredAt: new Date(now - 30_000).toISOString(),
            acknowledgedAt: new Date(now - 10_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      },
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(postSpy).not.toHaveBeenCalled();

    focused = false;
    fireEvent(window, new Event("blur"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(postSpy).not.toHaveBeenCalled();

    focused = true;
    visibility = "hidden";
    fireEvent(window, new Event("focus"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(postSpy).not.toHaveBeenCalled();

    visibility = "visible";
    fireEvent(document, new Event("visibilitychange"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(999);
    });
    expect(postSpy).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack", {
      body: {
        dedupKey: "ops:channel_offline:ch_1",
        acknowledged: true,
        seenOccurredAt: new Date(now - 60_000).toISOString(),
      },
    });
  });

  it("tracks per-alert versioned timers (M1): resets on newer lastOccurredAt, preserves existing timer when another alert arrives, and ignores channel_offline suppression bumps", async () => {
    vi.useFakeTimers();
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    const postSpy = vi.spyOn(client, "POST").mockImplementation(() => new Promise(() => {}) as never);

    const t3 = "2027-01-02T12:00:03.000Z";
    const t4 = "2027-01-02T12:00:04.000Z";
    const makeRuleAlert = (id: string, name: string, count: number, lastOccurredAt: string) => ({
      dedupKey: `ops:automation_failures:${id}`,
      faultDomain: `automation:${id}`,
      kind: "automation_failures" as const,
      sourceID: id,
      sourceName: name,
      title: `${name} failed ${count} times in a row`,
      occurrenceCount: count,
      suppressedCount: 0,
      firstTriggeredAt: t3,
      lastOccurredAt,
      updatedAt: lastOccurredAt,
    });

    const { queryClient } = renderAlertsPage({
      alertsResp: {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [makeRuleAlert("tsk_a", "Rule A", 3, t3)],
      },
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText("Rule A 规则连续失败 3 次")).toBeTruthy();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(900);
    });
    expect(postSpy).not.toHaveBeenCalled();

    await act(async () => {
      queryClient.setQueryData(["notifications", "alerts"], {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [makeRuleAlert("tsk_a", "Rule A", 4, t4)],
      });
      await vi.advanceTimersByTimeAsync(5);
    });
    expect(screen.getByText("Rule A 规则连续失败 4 次")).toBeTruthy();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(120);
    });
    expect(postSpy).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(880);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack", {
      body: {
        dedupKey: "ops:automation_failures:tsk_a",
        acknowledged: true,
        seenOccurredAt: t4,
      },
    });

    cleanup();
    postSpy.mockClear();

    const view2 = renderAlertsPage({
      alertsResp: {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [makeRuleAlert("tsk_a", "Rule A", 3, t3)],
      },
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(900);
    });
    await act(async () => {
      view2.queryClient.setQueryData(["notifications", "alerts"], {
        activeCount: 2,
        unacknowledgedCount: 2,
        items: [
          makeRuleAlert("tsk_a", "Rule A", 3, t3),
          makeRuleAlert("tsk_b", "Rule B", 3, t4),
        ],
      });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack", {
      body: {
        dedupKey: "ops:automation_failures:tsk_a",
        acknowledged: true,
        seenOccurredAt: t3,
      },
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(900);
    });
    expect(postSpy).toHaveBeenCalledTimes(2);
    expect(postSpy).toHaveBeenLastCalledWith("/api/v1/notifications/alerts/ack", {
      body: {
        dedupKey: "ops:automation_failures:tsk_b",
        acknowledged: true,
        seenOccurredAt: t4,
      },
    });

    cleanup();
    postSpy.mockClear();

    const view3 = renderAlertsPage({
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
            suppressedCount: 1,
            firstTriggeredAt: t3,
            lastOccurredAt: t3,
            updatedAt: t3,
          },
        ],
      },
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(800);
    });
    await act(async () => {
      view3.queryClient.setQueryData(["notifications", "alerts"], {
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
            suppressedCount: 2,
            firstTriggeredAt: t3,
            lastOccurredAt: t4,
            updatedAt: t4,
          },
        ],
      });
      await vi.advanceTimersByTimeAsync(200);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack", {
      body: {
        dedupKey: "ops:channel_offline:ch_1",
        acknowledged: true,
        seenOccurredAt: t4,
      },
    });
  });

  it("deduplicates in-flight ACK across Alerts page and SidebarHealthIndicator sharing one QueryClient (M3)", async () => {
    vi.useFakeTimers();
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    const postSpy = vi.spyOn(client, "POST").mockImplementation(() => new Promise(() => {}) as never);

    const t3 = "2027-01-02T12:00:03.000Z";
    renderAlertsPage({
      alertsResp: {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [
          {
            dedupKey: "ops:automation_failures:tsk_a",
            faultDomain: "automation:tsk_a",
            kind: "automation_failures",
            sourceID: "tsk_a",
            sourceName: "Rule A",
            title: "Rule A failed 3 times in a row",
            occurrenceCount: 3,
            suppressedCount: 0,
            firstTriggeredAt: t3,
            lastOccurredAt: t3,
            updatedAt: t3,
          },
        ],
      },
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(210);
    });
    const healthTrigger = screen.getByRole("button", { name: "1 项告警，1 项未查看" });
    fireEvent.click(healthTrigger);
    expect(screen.getAllByText("Rule A 规则连续失败 3 次").length).toBe(2);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(860);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);
  });

  it("silently retries auto-seen ACK after a failed attempt when alerts query refreshes (M4)", async () => {
    vi.useFakeTimers();
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    const errToast = vi.spyOn(toast, "error").mockImplementation(() => "");
    let postAttempt = 0;
    const postSpy = vi.spyOn(client, "POST").mockImplementation(async () => {
      postAttempt++;
      if (postAttempt === 1) {
        throw new Error("temporary network error");
      }
      return reply({});
    });

    const t3 = "2027-01-02T12:00:03.000Z";
    const { queryClient } = renderAlertsPage({
      alertsResp: {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [
          {
            dedupKey: "ops:automation_failures:tsk_a",
            faultDomain: "automation:tsk_a",
            kind: "automation_failures",
            sourceID: "tsk_a",
            sourceName: "Rule A",
            title: "Rule A failed 3 times in a row",
            occurrenceCount: 3,
            suppressedCount: 0,
            firstTriggeredAt: t3,
            lastOccurredAt: t3,
            updatedAt: t3,
          },
        ],
      },
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1050);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(errToast).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(postSpy).toHaveBeenCalledTimes(1);

    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["notifications", "alerts"] });
      await vi.advanceTimersByTimeAsync(0);
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1050);
    });
    expect(postSpy).toHaveBeenCalledTimes(2);
    expect(errToast).not.toHaveBeenCalled();
  });

  it("renders conditional sticky footer outside form, leaves dialog without subtitle, locks only conditions during save, shows save error in footer, and restores form focus", async () => {
    const now = Date.now();
    vi.spyOn(client, "POST").mockResolvedValue(reply({ deleted: true }));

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
        unacknowledgedCount: 0,
        items: [
          {
            dedupKey: "ops:outbox_failed:ch_1",
            faultDomain: "channel:ch_1",
            kind: "outbox_failed",
            sourceID: "ch_1",
            sourceName: "Acme EU",
            channelType: "slack",
            title: "2 messages failed",
            occurrenceCount: 2,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 60_000).toISOString(),
            lastOccurredAt: new Date(now - 60_000).toISOString(),
            acknowledgedAt: new Date(now - 30_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      },
    });

    const select = (await screen.findByLabelText("连续失败次数")) as HTMLSelectElement;
    fireEvent.change(select, { target: { value: "5" } });

    const form = container.querySelector("form[data-conditions-form]") as HTMLFormElement;
    const footer = container.querySelector("[data-settings-sticky-footer]") as HTMLElement;
    expect(footer).not.toBeNull();
    expect(form.contains(footer)).toBe(false);
    expect(within(footer).getByText("未保存的更改")).toBeTruthy();
    expect(within(footer).queryByRole("button", { name: "重置" })).toBeNull();
    const saveFooterBtn = within(footer).getByRole("button", { name: "保存" });
    expect(saveFooterBtn.getAttribute("form")).toBe("alert-conditions");

    fireEvent.click(screen.getByRole("link", { name: "通知" }));
    expect(await screen.findByText("放弃未保存的更改？")).toBeTruthy();
    expect(screen.queryByText("告警条件的修改还没有保存。")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "继续编辑" }));
    expect(router.state.location.pathname).toBe("/admin/alerts");

    fireEvent.click(saveFooterBtn);
    await vi.waitFor(() => expect(putSpy).toHaveBeenCalledTimes(1));
    expect(select.disabled).toBe(true);
    expect((screen.getByRole("switch", { name: "通道离线" }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(footer).getByRole("button", { name: "取消" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /清除「Acme EU/ }) as HTMLButtonElement).disabled).toBe(false);

    resolvePut({
      error: { code: "unavailable", message: "服务暂时不可用（503）" },
      response: new Response(null, { status: 503 }),
    });
    expect(await within(footer).findByRole("alert")).toBeTruthy();
    expect(within(footer).getByRole("alert").textContent).toBe("未能保存：服务暂时不可用（503）");
    expect(select.value).toBe("5");
    expect(select.disabled).toBe(false);

    const savedResp: NotificationAlertConfigResp = {
      ...DEFAULT_ALERT_CONFIG,
      automationFailures: { enabled: true, threshold: 5 },
    };
    putSpy.mockResolvedValueOnce(reply(savedResp));
    const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "");
    const retrySaveBtn = within(container.querySelector("[data-settings-sticky-footer]") as HTMLElement).getByRole(
      "button",
      { name: "保存" },
    );
    retrySaveBtn.focus();
    fireEvent.click(retrySaveBtn);

    await vi.waitFor(() => expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull());
    expect(toastSuccess).toHaveBeenCalledWith("已保存");
    expect(document.activeElement).toBe(form);

    fireEvent.change(select, { target: { value: "10" } });
    const cancelBtn = within(container.querySelector("[data-settings-sticky-footer]") as HTMLElement).getByRole(
      "button",
      { name: "取消" },
    );
    cancelBtn.focus();
    fireEvent.click(cancelBtn);
    await vi.waitFor(() => expect(container.querySelector("[data-settings-sticky-footer]")).toBeNull());
    expect(select.value).toBe("5");
    expect(document.activeElement).toBe(form);
  });

  it("shows already-resolved toast on 404 from clear and preserves list on background refresh failure", async () => {
    const infoToast = vi.spyOn(toast, "info").mockImplementation(() => "");
    vi.spyOn(client, "POST").mockResolvedValueOnce({
      error: { code: "not_found", message: "not found" },
      response: new Response(null, { status: 404 }),
    } as never);

    let failRefresh = false;
    const { container, queryClient } = renderAlertsPage({
      alertsResp: {
        activeCount: 1,
        unacknowledgedCount: 0,
        items: [
          {
            dedupKey: "ops:outbox_failed:ch_1",
            faultDomain: "channel:ch_1",
            kind: "outbox_failed",
            sourceID: "ch_1",
            sourceName: "bot_1",
            channelType: "telegram",
            title: "1 message failed",
            occurrenceCount: 1,
            suppressedCount: 0,
            firstTriggeredAt: new Date().toISOString(),
            lastOccurredAt: new Date().toISOString(),
            acknowledgedAt: new Date().toISOString(),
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

    const clearBtn = await screen.findByRole("button", { name: /清除「bot_1/ });
    fireEvent.click(clearBtn);
    await vi.waitFor(() => expect(infoToast).toHaveBeenCalledWith("告警已恢复"));

    failRefresh = true;
    await queryClient.refetchQueries({ queryKey: ["notifications", "alerts"] });
    await vi.waitFor(() =>
      expect(container.querySelector("[data-alerts-refresh-error]")).not.toBeNull(),
    );
    expect(screen.getByText("bot_1 有 1 条消息发送失败")).toBeTruthy();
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

    fireEvent.click(screen.getByRole("switch", { name: "未查看时重复提醒" }));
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

  it("renders channel SVG icons only for channel-scoped alerts and reuses cached custom icons passively", async () => {
    const now = Date.now();
    const { container } = renderAlertsPage({
      channelsResp: [
        {
          id: "ch_custom01",
          type: "custom-plugin",
          name: "Custom Bridge",
          icon: { path: "M4 12h16", viewBox: "0 0 24 24" },
        },
      ],
      alertsResp: {
        activeCount: 6,
        unacknowledgedCount: 0,
        items: [
          {
            dedupKey: "ops:channel_offline:ch_tg01",
            faultDomain: "channel:ch_tg01",
            kind: "channel_offline",
            sourceID: "ch_tg01",
            sourceName: "acme_support_bot",
            channelType: "telegram",
            title: "acme_support_bot is offline",
            occurrenceCount: 1,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 60 * 60_000).toISOString(),
            lastOccurredAt: new Date(now - 60 * 60_000).toISOString(),
            acknowledgedAt: new Date(now - 10 * 60_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
          {
            dedupKey: "ops:outbox_failed:ch_slack01",
            faultDomain: "channel:ch_slack01",
            kind: "outbox_failed",
            sourceID: "ch_slack01",
            sourceName: "Acme EU",
            channelType: "slack",
            title: "3 messages failed to send",
            occurrenceCount: 3,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 50 * 60_000).toISOString(),
            lastOccurredAt: new Date(now - 50 * 60_000).toISOString(),
            acknowledgedAt: new Date(now - 10 * 60_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
          {
            dedupKey: "ops:channel_offline:ch_custom01",
            faultDomain: "channel:ch_custom01",
            kind: "channel_offline",
            sourceID: "ch_custom01",
            sourceName: "Custom Bridge",
            channelType: "custom-plugin",
            title: "Custom Bridge is offline",
            occurrenceCount: 1,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 40 * 60_000).toISOString(),
            lastOccurredAt: new Date(now - 40 * 60_000).toISOString(),
            acknowledgedAt: new Date(now - 10 * 60_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
          {
            dedupKey: "ops:automation_failures:tsk_1",
            faultDomain: "automation:tsk_1",
            kind: "automation_failures",
            sourceID: "tsk_1",
            sourceName: "退款分诊",
            title: "退款分诊 failed 3 times in a row",
            occurrenceCount: 3,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 30 * 60_000).toISOString(),
            lastOccurredAt: new Date(now - 30 * 60_000).toISOString(),
            acknowledgedAt: new Date(now - 10 * 60_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
          {
            dedupKey: "ops:webhook_drop:wh_1",
            faultDomain: "webhook:wh_1",
            kind: "webhook_drop",
            sourceID: "wh_1",
            sourceName: "ops-relay",
            title: "ops-relay dropped 2 events",
            occurrenceCount: 2,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 20 * 60_000).toISOString(),
            lastOccurredAt: new Date(now - 20 * 60_000).toISOString(),
            acknowledgedAt: new Date(now - 10 * 60_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
          {
            dedupKey: "ops:outbox_failed:global",
            faultDomain: "outbox:global",
            kind: "outbox_failed",
            sourceID: "",
            sourceName: "",
            title: "5 messages failed to send",
            occurrenceCount: 5,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now - 10 * 60_000).toISOString(),
            lastOccurredAt: new Date(now - 10 * 60_000).toISOString(),
            acknowledgedAt: new Date(now - 5 * 60_000).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      },
    });

    await screen.findByText("acme_support_bot 通道离线");

    const tgTitle = container.querySelector('[data-alert-key="ops:channel_offline:ch_tg01"] [data-alert-title]') as HTMLElement;
    const slackTitle = container.querySelector('[data-alert-key="ops:outbox_failed:ch_slack01"] [data-alert-title]') as HTMLElement;
    const customTitle = container.querySelector('[data-alert-key="ops:channel_offline:ch_custom01"] [data-alert-title]') as HTMLElement;
    const autoTitle = container.querySelector('[data-alert-key="ops:automation_failures:tsk_1"] [data-alert-title]') as HTMLElement;
    const whTitle = container.querySelector('[data-alert-key="ops:webhook_drop:wh_1"] [data-alert-title]') as HTMLElement;
    const globalOutboxTitle = container.querySelector('[data-alert-key="ops:outbox_failed:global"] [data-alert-title]') as HTMLElement;

    expect(tgTitle.querySelector('svg[data-channel-icon="telegram"]')).not.toBeNull();
    expect(slackTitle.querySelector('svg[data-channel-icon="slack"]')).not.toBeNull();
    await vi.waitFor(() => {
      expect(customTitle.querySelector('svg[data-channel-custom-icon="svg"]')).not.toBeNull();
    });
    expect(autoTitle.querySelector("svg")).toBeNull();
    expect(whTitle.querySelector("svg")).toBeNull();
    expect(globalOutboxTitle.querySelector("svg")).toBeNull();
  });
});
