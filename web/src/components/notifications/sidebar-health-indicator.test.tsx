// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SidebarHealthIndicator } from "@/components/notifications/sidebar-health-indicator";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";

vi.hoisted(() => {
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;

function renderIndicator(isAdmin: boolean, healthData: { activeCount: number; items: unknown[] }) {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/notifications/health") return reply(healthData);
    return reply({});
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute({ component: () => <SidebarHealthIndicator isAdmin={isAdmin} /> });
  const home = createRoute({ getParentRoute: () => root, path: "/", component: () => null });
  const notif = createRoute({ getParentRoute: () => root, path: "/admin/notifications", component: () => null });
  const router = createRouter({
    routeTree: root.addChildren([home, notif]),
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

describe("SidebarHealthIndicator (Calm UI)", () => {
  it("renders nothing in DOM when activeCount === 0", async () => {
    const { container } = renderIndicator(true, { activeCount: 0, items: [] });
    await vi.waitFor(() => expect(client.GET).toHaveBeenCalledWith("/api/v1/notifications/health"));
    expect(container.querySelector("[data-sidebar-health-trigger]")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("renders compact count button and popover when activeCount > 0", async () => {
    const { router } = renderIndicator(true, {
      activeCount: 2,
      items: [
        {
          dedupKey: "ops:channel_offline:ch_1",
          kind: "channel_offline",
          sourceID: "ch_1",
          title: "Telegram 通道持续离线",
          summary: "acme_support_bot",
          link: "/channels/ch_1/info",
          firstTriggeredAt: new Date().toISOString(),
          updatedAt: new Date().toISOString(),
        },
        {
          dedupKey: "ops:outbox_failed",
          kind: "outbox_failed",
          sourceID: "",
          title: "发件箱有 3 条发送失败",
          summary: "首次 08:41",
          link: "/outbox?status=failed",
          firstTriggeredAt: new Date().toISOString(),
          mutedUntil: new Date(Date.now() + 86_400_000).toISOString(),
          updatedAt: new Date().toISOString(),
        },
      ],
    });

    const trigger = await screen.findByRole("button", { name: "2 项运维故障未恢复" });
    expect(trigger.textContent).toContain("2");

    fireEvent.click(trigger);
    expect(await screen.findByText("运维健康")).toBeTruthy();
    expect(screen.getByText("2 项未恢复")).toBeTruthy();
    expect(screen.getByText("Telegram 通道持续离线")).toBeTruthy();
    expect(screen.getByText(/已静默/)).toBeTruthy();

    const manageBtn = screen.getByRole("button", { name: "管理通知设置" });
    expect(manageBtn.querySelector("svg")).toBeNull();
    fireEvent.click(manageBtn);
    await vi.waitFor(() => expect(router.state.location.pathname).toBe("/admin/notifications"));
  });
});
