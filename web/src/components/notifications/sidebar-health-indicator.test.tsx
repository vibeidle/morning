// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SidebarHealthIndicator } from "@/components/notifications/sidebar-health-indicator";
import { client } from "@/lib/api";
import type { NotificationAlertsResp } from "@/lib/notifications";
import { chooseLocale } from "@/locales/locale-state";

vi.hoisted(() => {
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;

function renderIndicator(isAdmin: boolean, alertsData: NotificationAlertsResp) {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/notifications/alerts") return reply(alertsData);
    return reply({});
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute({ component: () => <SidebarHealthIndicator isAdmin={isAdmin} /> });
  const home = createRoute({ getParentRoute: () => root, path: "/", component: () => null });
  const alerts = createRoute({ getParentRoute: () => root, path: "/admin/alerts", component: () => null });
  const router = createRouter({
    routeTree: root.addChildren([home, alerts]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { ...view, router };
}

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

describe("SidebarHealthIndicator (B3 Calm UI)", () => {
  it("renders nothing in DOM when activeCount === 0", async () => {
    const { container } = renderIndicator(true, { activeCount: 0, unacknowledgedCount: 0, items: [] });
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledWith("/api/v1/notifications/alerts"));
    expect(container.querySelector("[data-sidebar-health-trigger]")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("renders icon + unacknowledged count and opens popover with suppressed subtitle and Manage alerts link", async () => {
    const now = Date.now();
    const { router } = renderIndicator(true, {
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
          link: "/channels/ch_1/info",
          occurrenceCount: 1,
          suppressedCount: 3,
          firstTriggeredAt: new Date(now - 120 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 120 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
        {
          dedupKey: "ops:outbox_failed:ch_2",
          faultDomain: "channel:ch_2",
          kind: "outbox_failed",
          sourceID: "ch_2",
          sourceName: "Acme EU",
          channelType: "slack",
          title: "3 messages failed to send",
          link: "/outbox?status=failed&channelID=ch_2",
          occurrenceCount: 3,
          suppressedCount: 0,
          firstTriggeredAt: new Date(now - 60 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 60 * 60_000).toISOString(),
          acknowledgedAt: new Date(now - 30 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
      ],
    });

    const trigger = await screen.findByRole("button", { name: "2 项告警，1 项未确认" });
    expect(trigger.querySelector("[data-health-count]")?.textContent).toBe("1");

    fireEvent.click(trigger);
    expect(await screen.findByText("告警")).toBeTruthy();
    expect(screen.getByText("1 项未确认")).toBeTruthy();
    expect(screen.getByText("acme_support_bot 通道持续离线")).toBeTruthy();
    expect(screen.getByText(/已抑制 3 条关联失败/)).toBeTruthy();
    expect(screen.getByText("发件箱有 3 条发送失败")).toBeTruthy();
    expect(screen.getByText(/已确认/)).toBeTruthy();

    const manageBtn = screen.getByRole("button", { name: "管理告警" });
    expect(manageBtn.querySelector("svg")).toBeNull();
    fireEvent.click(manageBtn);
    await vi.waitFor(() => expect(router.state.location.pathname).toBe("/admin/alerts"));
  });

  it("renders icon-only button without count badge when all active alerts are acknowledged", async () => {
    const now = Date.now();
    renderIndicator(true, {
      activeCount: 2,
      unacknowledgedCount: 0,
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
          firstTriggeredAt: new Date(now - 60 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 60 * 60_000).toISOString(),
          acknowledgedAt: new Date(now - 30 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
        {
          dedupKey: "ops:outbox_failed:global",
          faultDomain: "outbox:global",
          kind: "outbox_failed",
          sourceID: "",
          sourceName: "",
          title: "2 messages failed to send",
          occurrenceCount: 2,
          suppressedCount: 0,
          firstTriggeredAt: new Date(now - 50 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 50 * 60_000).toISOString(),
          acknowledgedAt: new Date(now - 20 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
      ],
    });

    const trigger = await screen.findByRole("button", { name: "2 项告警，均已确认" });
    expect(trigger.querySelector("[data-health-count]")).toBeNull();
    expect(trigger.textContent?.trim()).toBe("");

    fireEvent.click(trigger);
    expect(await screen.findByText("均已确认")).toBeTruthy();
  });
});
