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
import type { NotificationAlertsResp } from "@/lib/notifications";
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
}: {
  alertsResp?: NotificationAlertsResp;
  alertsPromise?: Promise<NotificationAlertsResp>;
  alertsError?: boolean;
} = {}) {
  const alerts: NotificationAlertsResp = alertsResp ?? {
    activeCount: 0,
    unacknowledgedCount: 0,
    items: [],
  };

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
    return reply({ items: [], pagination: {} });
  });

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });

  const root = createRootRoute({ component: AppLayout });
  const settings = createRoute({ getParentRoute: () => root, id: "settings", component: SettingsShell });
  const alertsRoute = createRoute({ getParentRoute: () => settings, path: "/admin/alerts", component: AdminAlertsPage });
  const outboxRoute = createRoute({ getParentRoute: () => root, path: "/outbox", component: () => <h1>Outbox</h1> });
  const router = createRouter({
    routeTree: root.addChildren([settings.addChildren([alertsRoute]), outboxRoute]),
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

describe("AdminAlertsPage (B1)", () => {
  it("renders calm EmptyState when activeCount === 0 with no form or filter toolbar", async () => {
    const { container } = renderAlertsPage();
    expect(await screen.findByText("当前运行正常")).toBeTruthy();
    expect(container.querySelector("form")).toBeNull();
    expect(container.querySelector("[data-alert-toolbar]")).toBeNull();
    expect(container.querySelector("[data-alert-note]")).toBeNull();
  });

  it("renders loading skeleton before initial load and load error card without claiming normal", async () => {
    let resolveAlerts!: (v: NotificationAlertsResp) => void;
    const pending = new Promise<NotificationAlertsResp>((resolve) => {
      resolveAlerts = resolve;
    });
    renderAlertsPage({ alertsPromise: pending });
    expect(await screen.findByRole("status", { name: "正在加载告警" })).toBeTruthy();
    expect(screen.queryByText("当前运行正常")).toBeNull();

    resolveAlerts({ activeCount: 0, unacknowledgedCount: 0, items: [] });
    expect(await screen.findByText("当前运行正常")).toBeTruthy();
    cleanup();

    renderAlertsPage({ alertsError: true });
    expect(await screen.findByText("没能读取告警")).toBeTruthy();
    expect(screen.queryByText("当前运行正常")).toBeNull();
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
});
