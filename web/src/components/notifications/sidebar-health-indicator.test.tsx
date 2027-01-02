// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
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
  return { ...view, queryClient, router };
}

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  vi.useRealTimers();
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

describe("SidebarHealthIndicator (B3 v4)", () => {
  it("renders nothing in DOM when activeCount === 0", async () => {
    const { container } = renderIndicator(true, { activeCount: 0, unacknowledgedCount: 0, items: [] });
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledWith("/api/v1/notifications/alerts"));
    expect(container.querySelector("[data-sidebar-health-trigger]")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("renders icon + unseen count and opens compact popover with red icons, single-fact subtitle, no header/summary, and Manage alerts link", async () => {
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

    const trigger = await screen.findByRole("button", { name: "2 项告警，1 项未查看" });
    expect(trigger.querySelector("[data-health-count]")?.textContent).toBe("1");

    fireEvent.click(trigger);
    expect(await screen.findByText("acme_support_bot 通道离线")).toBeTruthy();
    expect(screen.getByText("Acme EU 有 3 条消息发送失败")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "告警" })).toBeNull();
    expect(screen.queryByText(/未确认/)).toBeNull();
    expect(screen.queryByText(/已确认/)).toBeNull();
    expect(screen.queryByText(/已抑制/)).toBeNull();

    const rowIcons = document.querySelectorAll("[role='dialog'] svg.text-destructive");
    expect(rowIcons.length).toBe(2);

    const manageBtn = screen.getByRole("button", { name: "管理告警" });
    expect(manageBtn.querySelector("svg")).toBeNull();
    fireEvent.click(manageBtn);
    await vi.waitFor(() => expect(router.state.location.pathname).toBe("/admin/alerts"));
  });

  it("renders icon-only button without count badge when all active alerts have been viewed", async () => {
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

    const trigger = await screen.findByRole("button", { name: "2 项告警" });
    expect(trigger.querySelector("[data-health-count]")).toBeNull();
    expect(trigger.textContent?.trim()).toBe("");

    fireEvent.click(trigger);
    expect(await screen.findByText("2 条消息发送失败")).toBeTruthy();
    expect(screen.queryByText(/均已确认/)).toBeNull();
  });

  it("marks unseen popover alerts as viewed after 1s open while visible and focused, and cancels if closed early", async () => {
    vi.useFakeTimers();
    const now = Date.now();
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({}));
    vi.spyOn(document, "hasFocus").mockReturnValue(true);

    renderIndicator(true, {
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
          title: "3 messages failed to send",
          occurrenceCount: 3,
          suppressedCount: 0,
          firstTriggeredAt: new Date(now - 60 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 60 * 60_000).toISOString(),
          acknowledgedAt: new Date(now - 30 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
      ],
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    const trigger = screen.getByRole("button", { name: "2 项告警，1 项未查看" });

    fireEvent.click(trigger);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    expect(postSpy).not.toHaveBeenCalled();

    fireEvent.click(trigger);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(postSpy).not.toHaveBeenCalled();

    fireEvent.click(trigger);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });

    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy).toHaveBeenCalledWith("/api/v1/notifications/alerts/ack", {
      body: {
        dedupKey: "ops:channel_offline:ch_1",
        acknowledged: true,
        seenOccurredAt: new Date(now - 120 * 60_000).toISOString(),
      },
    });
  });

  it("resets open state when alerts clear to zero so a later alert stays closed and does not auto-ACK", async () => {
    vi.useFakeTimers();
    const now = Date.now();
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(reply({}));
    vi.spyOn(document, "hasFocus").mockReturnValue(true);

    const { container, queryClient } = renderIndicator(true, {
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
          firstTriggeredAt: new Date(now - 10 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 10 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
      ],
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    const trigger = screen.getByRole("button", { name: "1 项告警，1 项未查看" });
    fireEvent.click(trigger);
    expect(screen.getByText("acme_support_bot 通道离线")).toBeTruthy();

    await act(async () => {
      queryClient.setQueryData(["notifications", "alerts"], {
        activeCount: 0,
        unacknowledgedCount: 0,
        items: [],
      });
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(container.querySelector("[data-sidebar-health-trigger]")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();

    await act(async () => {
      queryClient.setQueryData(["notifications", "alerts"], {
        activeCount: 1,
        unacknowledgedCount: 1,
        items: [
          {
            dedupKey: "ops:outbox_failed:ch_2",
            faultDomain: "channel:ch_2",
            kind: "outbox_failed",
            sourceID: "ch_2",
            sourceName: "Acme EU",
            channelType: "slack",
            title: "2 messages failed to send",
            occurrenceCount: 2,
            suppressedCount: 0,
            firstTriggeredAt: new Date(now).toISOString(),
            lastOccurredAt: new Date(now).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      });
      await vi.advanceTimersByTimeAsync(0);
    });

    expect(container.querySelector("[data-sidebar-health-trigger]")).not.toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByText("Acme EU 有 2 条消息发送失败")).toBeNull();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(postSpy).not.toHaveBeenCalled();
  });

  it("renders channel SVG icons for channel alerts in the popover without extra channel requests", async () => {
    const now = Date.now();
    const { queryClient } = renderIndicator(true, {
      activeCount: 3,
      unacknowledgedCount: 2,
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
          firstTriggeredAt: new Date(now - 30 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 30 * 60_000).toISOString(),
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
          occurrenceCount: 3,
          suppressedCount: 0,
          firstTriggeredAt: new Date(now - 20 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 20 * 60_000).toISOString(),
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
          firstTriggeredAt: new Date(now - 10 * 60_000).toISOString(),
          lastOccurredAt: new Date(now - 10 * 60_000).toISOString(),
          acknowledgedAt: new Date(now - 5 * 60_000).toISOString(),
          updatedAt: new Date(now).toISOString(),
        },
      ],
    });
    queryClient.setQueryData(["sidebar-channels"], [
      { id: "ch_2", type: "slack", name: "Acme EU", icon: { path: "M4 12h16", viewBox: "0 0 24 24" } },
    ]);

    const trigger = await screen.findByRole("button", { name: "3 项告警，2 项未查看" });
    fireEvent.click(trigger);

    const dialog = await screen.findByRole("dialog", { name: "告警" });
    expect(dialog.querySelector('svg[data-channel-icon="telegram"]')).not.toBeNull();
    expect(dialog.querySelector('svg[data-channel-custom-icon="svg"]')).not.toBeNull();
    expect(dialog.querySelectorAll("svg[data-channel-icon], svg[data-channel-custom-icon]").length).toBe(2);
    expect(vi.mocked(client.GET)).not.toHaveBeenCalledWith("/api/v1/channels", expect.anything());
  });
});
