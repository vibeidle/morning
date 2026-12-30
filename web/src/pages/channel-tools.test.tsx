// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { channelPlatformActions } from "@/components/channel/channel-platform-actions";
import { client } from "@/lib/api";
import { channelsText } from "@/locales/channels";
import { chooseLocale } from "@/locales/locale-state";
import ChannelToolsPage from "./channel-tools";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("min-width: 960px"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => { cleanup(); vi.restoreAllMocks(); });

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

function mountChannelTools(initialEntry: string) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute();
  const toolsRoute = createRoute({
    getParentRoute: () => root,
    path: "/channels/$channelID/tools",
    component: ChannelToolsPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([toolsRoute]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  });
  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return query;
}

it("routes the Channel overflow menu Tools action directly to /ai/tools?channel=<channelID>", () => {
  const actions = channelPlatformActions("ch_demo", undefined, { isAdmin: true });
  const toolsAction = actions.find((a) => a.label === channelsText.tools);
  expect(toolsAction).toBeTruthy();
  expect(toolsAction && "link" in toolsAction ? toolsAction.link : undefined).toEqual({
    to: "/ai/tools",
    search: { channel: "ch_demo" },
  });
});

it("shows persisted snapshot tools when a Channel is offline instead of hiding them behind an empty state", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return ok({ id: "ch_off", morningID: "mo_1", type: "calendar", name: "Work Calendar", online: false });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({
        online: false,
        items: [
          { name: "calendar.create_event", description: "Create calendar event", readOnly: false, inputSchema: { type: "object", properties: { title: { type: "string" } } } },
          { name: "message.send", description: "Send message", readOnly: false },
        ],
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = mountChannelTools("/channels/ch_off/tools");
  try {
    expect(await screen.findByText("calendar.create_event")).toBeTruthy();
    expect(screen.getByText("message.send")).toBeTruthy();
    expect(screen.getByText(channelsText.channelOffline)).toBeTruthy();
    expect(screen.queryByText(channelsText.toolsShowWhileTheAccountIsOnline)).toBeNull();
  } finally {
    query.clear();
  }
});

it("shows offline empty state when an offline Channel has no persisted tool snapshot", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return ok({ id: "ch_empty", morningID: "mo_1", type: "slack", name: "Empty Slack", online: false });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({ online: false, items: [] });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = mountChannelTools("/channels/ch_empty/tools");
  try {
    expect(await screen.findByText(channelsText.channelOffline)).toBeTruthy();
    expect(screen.getByText(channelsText.toolsShowWhileTheAccountIsOnline)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("lets users inspect a selected offline snapshot tool while disabling execution", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels/{channelID}") {
      return ok({ id: "ch_off", morningID: "mo_1", type: "calendar", name: "Work Calendar", online: false });
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({
        online: false,
        items: [
          { name: "calendar.create_event", description: "Create calendar event", readOnly: true, inputSchema: { type: "object", properties: { title: { type: "string" } } } },
        ],
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = mountChannelTools("/channels/ch_off/tools?tool=calendar.create_event");
  try {
    expect(await screen.findByRole("heading", { level: 2, name: "calendar.create_event" })).toBeTruthy();
    expect(screen.getByText(channelsText.offlineSnapshotHint)).toBeTruthy();
    const runBtn = screen.getByRole("button", { name: channelsText.run }) as HTMLButtonElement;
    expect(runBtn.disabled).toBe(true);
  } finally {
    query.clear();
  }
});
