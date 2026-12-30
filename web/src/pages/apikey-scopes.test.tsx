// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { AppLayout } from "@/components/layout/app-layout";
import { client } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { adminAPIKeysChinese } from "@/locales/admin-apikeys";
import { operationsControlsText } from "@/locales/operations-controls";
import { events } from "@/lib/events";
import AdminAPIKeysPage from "./admin-apikeys";
import { AdminAPIKeyEditPage, AdminAPIKeyNewPage } from "./admin-apikey-form";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
  window.matchMedia = ((media: string) => ({ matches: true, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => { cleanup(); vi.restoreAllMocks(); });
const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

function mountAPIKeys(initialPath = "/admin/apikeys") {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const listRoute = createRoute({ getParentRoute: () => root, path: "/admin/apikeys", component: AdminAPIKeysPage });
  const newRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/apikeys/new",
    validateSearch: (s: Record<string, unknown>) => ({
      preset: typeof s.preset === "string" ? s.preset : undefined,
      from: typeof s.from === "string" ? s.from : undefined,
    }),
    component: AdminAPIKeyNewPage,
  });
  const editRoute = createRoute({
    getParentRoute: () => root,
    path: "/admin/apikeys/$apiKeyID",
    component: AdminAPIKeyEditPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([listRoute, newRoute, editRoute]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return {
    router,
    ...render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>),
  };
}

it("shows Channel and People & Groups navigation for a channel-scoped key session", async () => {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  const query = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  query.setQueryData(["me"], { kind: "apikey", channelPermissions: [{ channelID: "ch_one", readOnly: true }] });
  query.setQueryData(["sidebar-channels"], [{ id: "ch_one", type: "mock", name: "授权通道" }]);
  const root = createRootRoute({ component: AppLayout });
  const route = createRoute({ getParentRoute: () => root, path: "/channels", component: () => <h1>授权通道</h1> });
  const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: ["/channels"] }) });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: "主导航" });
  expect(within(nav).getByRole("link", { name: /授权通道/ })).toBeTruthy();
  expect(within(nav).getAllByRole("link").map((link) => link.getAttribute("href"))).toEqual(["/entities", "/channels/ch_one"]);
});

it("hides People & Groups navigation for a key session without channel permissions", async () => {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  const query = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  query.setQueryData(["me"], { kind: "apikey", channelPermissions: [], allChannels: false, workspaceRead: true });
  query.setQueryData(["sidebar-channels"], []);
  const root = createRootRoute({ component: AppLayout });
  const route = createRoute({ getParentRoute: () => root, path: "/workspace", component: () => <h1>工作区</h1> });
  const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: ["/workspace"] }) });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: "主导航" });
  expect(within(nav).queryByRole("link", { name: /人与群/ })).toBeNull();
});

it("creates mixed per-channel grants via Custom preset and 3-way channel selector", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => ok(path === "/api/v1/channels" ? { items: [{ id: "ch_one", type: "mock", name: "家庭Discord" }, { id: "ch_two", type: "mock", name: "销售部Mattermost" }], pagination: {} } : { items: [], pagination: {} })) as never);
  const post = vi.spyOn(client, "POST").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => ok({ ...opts.body, id: "key", key: "synthetic-created-key" })) as never);
  const { router } = mountAPIKeys();
  fireEvent.click(await screen.findByRole("link", { name: /创建/ }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/new"));
  fireEvent.click(within(await screen.findByRole("radiogroup", { name: adminAPIKeysChinese.presetLabel })).getByRole("radio", { name: new RegExp(adminAPIKeysChinese.presetCustom) }));
  fireEvent.click(within(screen.getByRole("radiogroup", { name: adminAPIKeysChinese.channelScopeAria })).getByRole("radio", { name: adminAPIKeysChinese.scopeSelected }));
  fireEvent.click(within(screen.getByRole("radiogroup", { name: "权限：家庭Discord" })).getByRole("radio", { name: adminAPIKeysChinese.readWrite }));
  fireEvent.click(within(screen.getByRole("radiogroup", { name: "权限：销售部Mattermost" })).getByRole("radio", { name: adminAPIKeysChinese.readOnly }));
  fireEvent.click(screen.getByRole("switch", { name: adminAPIKeysChinese.allowPeerShare }));
  fireEvent.click(screen.getByRole("switch", { name: adminAPIKeysChinese.allowChannel }));
  fireEvent.click(screen.getByRole("button", { name: adminAPIKeysChinese.create }));
  await screen.findByText("synthetic-created-key");
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/apikeys", {
    body: {
      admin: false,
      name: "",
      status: 1,
      channelPermissions: [{ channelID: "ch_one", readOnly: false }, { channelID: "ch_two", readOnly: true }],
      allChannels: false,
      allChannelsReadOnly: false,
      channelAccess: true,
      morningAccess: false,
      workspaceRead: false,
    },
  }));
});

it("creates channel registration preset with channelAccess only and no channel read/write grants", async () => {
  vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [], pagination: {} }) as never);
  const post = vi.spyOn(client, "POST").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => ok({ ...opts.body, id: "key_reg", key: "sk-channel-reg" })) as never);
  const { router } = mountAPIKeys();
  fireEvent.click(await screen.findByRole("link", { name: /创建/ }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/new"));
  fireEvent.click(within(await screen.findByRole("radiogroup", { name: adminAPIKeysChinese.presetLabel })).getByRole("radio", { name: new RegExp(adminAPIKeysChinese.presetChannelRegister) }));
  expect(screen.getByText(adminAPIKeysChinese.channelRegisterOnlyTitle)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: adminAPIKeysChinese.create }));
  await screen.findByText("sk-channel-reg");
  expect(post).toHaveBeenCalledWith("/api/v1/apikeys", {
    body: {
      admin: false,
      name: "",
      status: 1,
      channelPermissions: [],
      allChannels: false,
      allChannelsReadOnly: false,
      channelAccess: true,
      morningAccess: false,
      workspaceRead: false,
    },
  });
});

it("creates an administrator key with implied grants unset", async () => {
  vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [], pagination: {} }) as never);
  vi.spyOn(client, "POST").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
    if (opts.body.admin !== true || opts.body.allChannelsReadOnly || opts.body.allChannels || opts.body.channelAccess || opts.body.morningAccess || opts.body.workspaceRead) {
      throw new Error("Contradictory admin grants");
    }
    return ok({ ...opts.body, id: "key_admin", key: "sk-synthetic-admin" });
  }) as never);
  const { router } = mountAPIKeys();
  fireEvent.click(await screen.findByRole("link", { name: /创建/ }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/new"));
  fireEvent.click(within(await screen.findByRole("radiogroup", { name: adminAPIKeysChinese.presetLabel })).getByRole("radio", { name: new RegExp(adminAPIKeysChinese.presetCustom) }));
  fireEvent.click(screen.getByRole("switch", { name: adminAPIKeysChinese.adminGrant }));
  fireEvent.click(screen.getByRole("button", { name: adminAPIKeysChinese.create }));
  expect(await screen.findByText("sk-synthetic-admin")).toBeTruthy();
});

it("keeps environment-managed key actions read-only", async () => {
  vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [{ id: "key_env", name: "MORNING_ADMIN_KEY", admin: true, readOnly: true, key: "sk-env", status: 1, allChannels: false, allChannelsReadOnly: false, channelPermissions: [], channelAccess: false, morningAccess: false, workspaceRead: false }], pagination: {} }) as never);
  mountAPIKeys();
  const row = (await screen.findByRole("img", { name: "环境管理" })).closest("tr")!;
  fireEvent.keyDown(row, { key: "F10", shiftKey: true });
  expect(screen.queryByRole("button", { name: "MORNING_ADMIN_KEY 的操作" })).toBeNull();
  expect(row.textContent).not.toContain("sk-env");
});

it("toggles workspaceRead independently in edit mode with scope hint", async () => {
  let row = { id: "key_ws", name: "Library reader", status: 1, admin: false, readOnly: false, channelPermissions: [], allChannels: false, allChannelsReadOnly: false, channelAccess: false, morningAccess: false, workspaceRead: false };
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/apikeys/{apiKeyID}") return Promise.resolve(ok(row));
    return Promise.resolve(ok({ items: path === "/api/v1/channels" ? [] : [row], pagination: {} }));
  }) as never);
  const put = vi.spyOn(client, "PUT").mockImplementation(((_path: string, opts: { body: typeof row }) => {
    row = { ...row, ...opts.body };
    return Promise.resolve(ok(row));
  }) as never);
  const { router } = mountAPIKeys();
  fireEvent.pointerDown(await screen.findByRole("button", { name: formatMessage(operationsControlsText.actionsFor, { name: "Library reader" }) }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(await screen.findByRole("menuitem", { name: adminAPIKeysChinese.edit }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys/key_ws"));
  const wsSwitch = await screen.findByRole("switch", { name: adminAPIKeysChinese.allowWorkspaceRead });
  expect(screen.getByText(adminAPIKeysChinese.workspaceReadHint)).toBeTruthy();
  fireEvent.click(wsSwitch);
  fireEvent.click(screen.getByRole("button", { name: adminAPIKeysChinese.save }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/admin/apikeys"));
  expect(put).toHaveBeenCalledWith("/api/v1/apikeys/{apiKeyID}", expect.objectContaining({
    body: expect.objectContaining({ workspaceRead: true, allChannels: false, channelPermissions: [] }),
  }));
});
