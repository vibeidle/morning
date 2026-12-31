// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import { AppLayout } from "./app-layout";
import { PageHeader } from "./page";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

afterEach(() => { cleanup(); delete window.morningBridge; chooseLocale(""); vi.restoreAllMocks(); });

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

it("renames a page title in place on Enter and cancels on Escape", async () => {
  chooseLocale("en");
  const rename = vi.fn(async () => undefined);
  const { rerender } = render(<PageHeader title="Design handbook" onTitleRename={rename} />);
  const header = screen.getByRole("region", { name: "Page header" });
  expect(within(header).getByRole("heading", { level: 1, name: "Design handbook" })).toBeTruthy();
  expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: "Design handbook" }));
  const input = screen.getByRole("textbox", { name: "Rename Design handbook" });
  expect(input.hasAttribute("data-library-rename")).toBe(true);
  expect(within(header).getByRole("textbox", { name: "Rename Design handbook" })).toBe(input);
  fireEvent.change(input, { target: { value: "New handbook" } });
  fireEvent.keyDown(input, { key: "Enter" });
  expect(rename).toHaveBeenCalledWith("New handbook");
  await screen.findByRole("button", { name: "Design handbook" });
  rerender(<PageHeader title="Design handbook" onTitleRename={rename} />);
  fireEvent.click(screen.getByRole("button", { name: "Design handbook" }));
  const cancelled = screen.getByRole("textbox", { name: "Rename Design handbook" });
  fireEvent.change(cancelled, { target: { value: "Discarded" } });
  fireEvent.keyDown(cancelled, { key: "Escape" });
  expect(rename).toHaveBeenCalledTimes(1);
});

it("handles global Cmd+P inside document editor, yields Cmd+K to document editor, and toggles shortcut help on Cmd+/", async () => {
  localStorage.clear();
  chooseLocale("en");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const workspace = createRoute({
    getParentRoute: () => root,
    path: "/workspace",
    component: () => (
      <div>
        <button type="button">Outside button</button>
        <div data-document-editor="">
          <div className="ProseMirror" tabIndex={0} data-testid="fake-pm">Document text</div>
        </div>
      </div>
    ),
  });
  const router = createRouter({
    routeTree: root.addChildren([workspace]),
    history: createMemoryHistory({ initialEntries: ["/workspace"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });

  const pm = await screen.findByTestId("fake-pm");
  pm.focus();
  fireEvent.keyDown(pm, { key: "k", code: "KeyK", metaKey: true });
  expect(screen.queryByRole("dialog", { name: shellText("ShellQuickOpenTitle") })).toBeNull();

  fireEvent.keyDown(pm, { key: "p", code: "KeyP", metaKey: true });
  expect(await screen.findByRole("dialog", { name: shellText("ShellQuickOpenTitle") })).toBeTruthy();

  fireEvent.keyDown(document, { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("ShellQuickOpenTitle") })).toBeNull());

  const outsideBtn = screen.getByRole("button", { name: "Outside button" });
  outsideBtn.focus();
  fireEvent.keyDown(outsideBtn, { key: "k", code: "KeyK", metaKey: true });
  expect(await screen.findByRole("dialog", { name: shellText("ShellQuickOpenTitle") })).toBeTruthy();

  fireEvent.keyDown(document, { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("ShellQuickOpenTitle") })).toBeNull());

  fireEvent.keyDown(window, { key: "/", code: "Slash", metaKey: true });
  const helpDialog = within(await screen.findByRole("dialog", { name: shellText("ShellKeyboardShortcuts") }));
  const globalRegion = helpDialog.getByRole("region", { name: shellText("ShortcutGroupGlobal") });
  const quickOpenRow = within(globalRegion).getByText(shellText("ShortcutQuickOpen")).parentElement;
  expect(quickOpenRow).toBeTruthy();
  const quickOpenKeys = Array.from(quickOpenRow!.querySelectorAll("kbd")).map((el) => el.textContent);
  expect(quickOpenKeys).toContain("P");
  expect(quickOpenKeys).not.toContain("K");
  expect(helpDialog.getByText(shellText("ShortcutGroupTable"))).toBeTruthy();
  const docRegion = helpDialog.getByRole("region", { name: shellText("ShortcutGroupDocument") });
  const docLinkRow = within(docRegion).getByText(shellText("ShortcutDocLink")).parentElement;
  expect(docLinkRow).toBeTruthy();
  expect(Array.from(docLinkRow!.querySelectorAll("kbd")).map((el) => el.textContent)).toContain("K");

  fireEvent.keyDown(window, { key: "/", code: "Slash", metaKey: true });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("ShellKeyboardShortcuts") })).toBeNull());

  const sidebar = within(screen.getByRole("complementary"));
  expect(sidebar.queryByRole("button", { name: shellText("ShellKeyboardShortcuts") })).toBeNull();
  expect(sidebar.getByRole("button", { name: shellText("ShellSettings") })).toBeTruthy();

  const moreButton = sidebar.getByRole("button", { name: shellText("ShellMore") });
  fireEvent.pointerDown(moreButton, { button: 0, ctrlKey: false, pointerType: "mouse" });
  const menu = await screen.findByRole("menu");
  const shortcutsItem = within(menu).getByRole("menuitem", { name: new RegExp(`^${shellText("ShellKeyboardShortcuts")}$`) });
  const docsItem = within(menu).getByRole("menuitem", { name: new RegExp(`^${shellText("ShellAPIDocs")}$`) });
  const logoutItem = within(menu).getByRole("menuitem", { name: new RegExp(`^${shellText("ShellLogout")}$`) });
  const menuEntries = Array.from(menu.querySelectorAll('[role="menuitem"], [role="separator"]'));
  expect(menuEntries).toHaveLength(5);
  expect(menuEntries[0]?.getAttribute("role")).toBe("separator");
  expect(menuEntries[1]).toBe(shortcutsItem);
  expect(menuEntries[2]).toBe(docsItem);
  expect(menuEntries[3]?.getAttribute("role")).toBe("separator");
  expect(menuEntries[4]).toBe(logoutItem);

  fireEvent.click(shortcutsItem);
  expect(await screen.findByRole("dialog", { name: shellText("ShellKeyboardShortcuts") })).toBeTruthy();
  fireEvent.keyDown(document, { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("ShellKeyboardShortcuts") })).toBeNull());

  fireEvent.pointerDown(moreButton, { button: 0, ctrlKey: false, pointerType: "mouse" });
  const reopenedMenu = await screen.findByRole("menu");
  expect(within(reopenedMenu).getByRole("menuitem", { name: new RegExp(`^${shellText("ShellAPIDocs")}$`) })).toBeTruthy();
  expect(within(reopenedMenu).getByRole("menuitem", { name: new RegExp(`^${shellText("ShellLogout")}$`) })).toBeTruthy();
  fireEvent.keyDown(document, { key: "Escape" });
  query.clear();
});

it("toggles docked sidebar on non-macOS Ctrl+\\ and filters shortcut help by non-admin permissions", async () => {
  localStorage.clear();
  chooseLocale("en");
  Object.defineProperty(window.navigator, "userAgentData", { configurable: true, value: undefined });
  Object.defineProperty(window.navigator, "platform", { configurable: true, value: "Win32" });
  vi.stubGlobal("matchMedia", (media: string) => ({
    matches: media === "(min-width: 720px)",
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  }));

  const principal = { kind: "apikey", admin: false, workspaceRead: true, channelPermissions: [] };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok(principal);
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], principal);
  const root = createRootRoute({ component: AppLayout });
  const channels = createRoute({
    getParentRoute: () => root,
    path: "/channels",
    component: () => <div>Channels view</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([channels]),
    history: createMemoryHistory({ initialEntries: ["/channels"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  expect(await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") })).toBeTruthy();

  const nonAdminSidebar = within(screen.getByRole("complementary"));
  expect(nonAdminSidebar.queryByRole("button", { name: shellText("ShellKeyboardShortcuts") })).toBeNull();
  expect(nonAdminSidebar.queryByRole("button", { name: shellText("ShellSettings") })).toBeNull();
  expect(nonAdminSidebar.getByRole("button", { name: shellText("ShellMore") })).toBeTruthy();

  fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, metaKey: false });
  await waitFor(() => expect(screen.queryByRole("navigation", { name: shellText("ShellMainNavigation") })).toBeNull());

  fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, metaKey: false });
  expect(await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") })).toBeTruthy();

  fireEvent.keyDown(window, { key: "/", code: "Slash", ctrlKey: true, metaKey: false });
  const helpDialog = within(await screen.findByRole("dialog", { name: shellText("ShellKeyboardShortcuts") }));
  expect(helpDialog.queryByText(shellText("ShortcutQuickOpen"))).toBeNull();
  expect(helpDialog.queryByText(shellText("ShortcutOpenSettings"))).toBeNull();
  expect(helpDialog.getByText(shellText("ShortcutDocFind"))).toBeTruthy();
  expect(helpDialog.queryByText(shellText("ShortcutDocSave"))).toBeNull();
  const sidebarRow = helpDialog.getByText(shellText("ShortcutToggleSidebar")).parentElement;
  expect(Array.from(sidebarRow!.querySelectorAll("kbd")).map((el) => el.textContent)).toEqual(["Ctrl", "\\"]);

  fireEvent.keyDown(document, { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("ShellKeyboardShortcuts") })).toBeNull());
  vi.unstubAllGlobals();
  query.clear();
});

it("places keyboard shortcuts alongside API documentation in the desktop More menu without a standalone button", async () => {
  localStorage.clear();
  chooseLocale("en");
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
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const sidebar = within(await screen.findByRole("complementary"));
  expect(sidebar.queryByRole("button", { name: shellText("ShellKeyboardShortcuts") })).toBeNull();
  expect(sidebar.getByRole("button", { name: shellText("ShellSettings") })).toBeTruthy();

  fireEvent.pointerDown(sidebar.getByRole("button", { name: shellText("ShellMore") }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  const menu = await screen.findByRole("menu");
  const shortcutsItem = within(menu).getByRole("menuitem", { name: new RegExp(`^${shellText("ShellKeyboardShortcuts")}$`) });
  const docsItem = within(menu).getByRole("menuitem", { name: new RegExp(`^${shellText("ShellAPIDocs")}$`) });
  const menuEntries = Array.from(menu.querySelectorAll('[role="menuitem"], [role="separator"]'));
  expect(menuEntries).toEqual([shortcutsItem, docsItem]);
  expect(within(menu).queryByRole("menuitem", { name: shellText("ShellLogout") })).toBeNull();

  fireEvent.click(shortcutsItem);
  expect(await screen.findByRole("dialog", { name: shellText("ShellKeyboardShortcuts") })).toBeTruthy();
  fireEvent.keyDown(document, { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("ShellKeyboardShortcuts") })).toBeNull());
  query.clear();
});

it("M18: drives primary Automations nav badge from unfiltered attention.counts.all (even with 0 drafts) and shows 500+ when truncated", async () => {
  localStorage.clear();
  chooseLocale("zh-Hans");
  let truncated = false;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/attention") {
      return ok({
        counts: { all: truncated ? 500 : 7, outbox: 0, action: 2, question: 1, attention: 4 },
        truncated,
        items: [],
      });
    }
    if (path === "/api/v1/outbox") return ok({ items: [], total: 0, pagination: {} });
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const automations = createRoute({ getParentRoute: () => root, path: "/automations", component: () => <h1>Automations</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant, automations]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  const autoLink = within(nav).getByRole("link", { name: new RegExp(shellText("ShellAutomations")) });
  await waitFor(() => expect(autoLink.textContent).toContain("7"));

  truncated = true;
  await query.invalidateQueries({ queryKey: ["attention"] });
  await waitFor(() => expect(autoLink.textContent).toContain("500+"));
  query.clear();
});

it("Wave 2B: renders flat sorted sidebar across all 4 states (local, remote source, offline, pending claim) and paginates beyond 100 channels", async () => {
  localStorage.clear();
  chooseLocale("zh-Hans");
  const channelRequests: Array<Record<string, unknown>> = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/channels") {
      const q = opts?.params?.query ?? {};
      channelRequests.push(q);
      if (!q.after) {
        return ok({
          items: [
            { id: "ch_r_pend", morningID: "mo_studio", morningName: "Mac Studio", remote: true, type: "discord", name: "工作Discord", online: false, ownershipState: "pending_claim", source: { viaMorningID: "mo_studio", viaMorningName: "Mac Studio" } },
            { id: "ch_r_off", morningID: "mo_nas", morningName: "办公室 NAS", remote: true, type: "dingtalk", name: "仓库钉钉", online: false, source: { viaMorningID: "mo_nas", viaMorningName: "办公室 NAS" } },
            { id: "ch_l_2", morningID: "mo_local", remote: false, type: "mattermost", name: "销售部Mattermost", online: true },
          ],
          pagination: { has_more_after: true, after_cursor: "cursor_p2" },
        });
      }
      return ok({
        items: [
          { id: "ch_l_1", morningID: "mo_local", remote: false, type: "discord", name: "家庭Discord", online: true },
          { id: "ch_r_1", morningID: "mo_hub", morningName: "Team Hub", remote: true, type: "discord", name: "客服一号", online: true, source: { viaMorningID: "mo_hub", viaMorningName: "Team Hub" } },
          { id: "ch_r_2", morningID: "mo_mbp", morningName: "AlexMBP", remote: true, type: "discord", name: "客服一号", online: true, source: { viaMorningID: "mo_mbp", viaMorningName: "AlexMBP" } },
        ],
        pagination: { has_more_after: false },
      });
    }
    if (path === "/api/v1/channel-claims") {
      return ok({
        items: [{ id: "clm_1", channelID: "ch_r_pend", incomingPeerDeviceID: "mo_studio", status: "pending" }],
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const channel = createRoute({ getParentRoute: () => root, path: "/channels/$channelID", component: () => <h1>Channel</h1> });
  const remoteDetail = createRoute({ getParentRoute: () => root, path: "/admin/remotes/$remoteID", component: () => <h1>Remote</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant, channel, remoteDetail]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  const channelsGroup = within(nav).getByRole("group", { name: shellText("ShellChannels") });

  await waitFor(() => expect(channelsGroup.querySelectorAll("[data-sidebar-channel]").length).toBe(6));
  expect(channelRequests.some((q) => q.limit === 500 && !q.after)).toBe(true);
  expect(channelRequests.some((q) => q.limit === 500 && q.after === "cursor_p2")).toBe(true);

  const orderedIDs = Array.from(channelsGroup.querySelectorAll("[data-sidebar-channel]")).map((el) =>
    el.getAttribute("data-sidebar-channel"),
  );
  expect(orderedIDs.slice(0, 2)).toEqual(["ch_l_1", "ch_l_2"]);
  expect(new Set(orderedIDs.slice(2))).toEqual(new Set(["ch_r_1", "ch_r_2", "ch_r_off", "ch_r_pend"]));

  const localRow = channelsGroup.querySelector('[data-sidebar-channel="ch_l_1"]') as HTMLElement;
  expect(localRow.getAttribute("data-sidebar-state")).toBe("local");
  expect(localRow.textContent).toBe("家庭Discord");

  const remote1 = channelsGroup.querySelector('[data-sidebar-channel="ch_r_1"]') as HTMLElement;
  const remote2 = channelsGroup.querySelector('[data-sidebar-channel="ch_r_2"]') as HTMLElement;
  expect(remote1.textContent).toContain("Team Hub");
  expect(remote2.textContent).toContain("AlexMBP");

  const offlineRow = channelsGroup.querySelector('[data-sidebar-channel="ch_r_off"]') as HTMLElement;
  expect(offlineRow.textContent).toContain(shellText("ShellOfflineShort"));
  expect(offlineRow.getAttribute("title")).toContain("办公室 NAS");

  const pendingRow = channelsGroup.querySelector('[data-sidebar-channel="ch_r_pend"]') as HTMLAnchorElement;
  expect(pendingRow.getAttribute("data-sidebar-state")).toBe("pending");
  expect(pendingRow.textContent).toContain(shellText("ShellPendingShort"));
  expect(pendingRow.getAttribute("href")).toBe("/admin/remotes/mo_studio");

  query.clear();
});

it("displays owning device name for multi-hop remote channels and constrains sidebar row overflow", async () => {
  localStorage.clear();
  chooseLocale("zh-Hans");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/morning") return ok({ id: "mo_win", name: "Win-Client" });
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          {
            id: "ch_a0001",
            morningID: "mo_mac",
            morningName: "Mac-Source",
            remote: true,
            type: "discord",
            name: "华东大客户Discord群通道",
            online: true,
            source: {
              ownerMorningID: "mo_mac",
              ownerMorningName: "Mac-Source",
              viaMorningID: "mo_hub",
              viaMorningName: "Team-Hub",
            },
          },
        ],
        pagination: { has_more_after: false },
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const channel = createRoute({ getParentRoute: () => root, path: "/channels/$channelID", component: () => <h1>Channel</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant, channel]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  expect(nav.className).toContain("overflow-x-hidden");
  const channelsGroup = within(nav).getByRole("group", { name: shellText("ShellChannels") });
  expect(channelsGroup.className).toContain("min-w-0");
  expect(channelsGroup.className).toContain("overflow-hidden");

  const row = await waitFor(() => {
    const el = channelsGroup.querySelector('[data-sidebar-channel="ch_a0001"]');
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(row.className).toContain("min-w-0");
  expect(row.className).toContain("overflow-hidden");
  expect(row.textContent).toContain("Mac-Source");
  expect(row.textContent).not.toContain("Team-Hub");

  const sourceSpan = within(row).getByText("Mac-Source");
  expect(sourceSpan.getAttribute("title")).toBe("Mac-Source");
  expect(sourceSpan.className).toContain("max-w-[42%]");
  expect(sourceSpan.className).toContain("truncate");
  query.clear();
});

it("M8: never falls back to ownerMorningID to build a /admin/remotes link in sidebar for detached or via-less remote channels", async () => {
  localStorage.clear();
  chooseLocale("zh-Hans");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/morning") return ok({ id: "mo_win", name: "Win-Client" });
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          {
            id: "ch_det_side",
            morningID: "mo_old",
            morningName: "Old-Mac",
            remote: true,
            type: "discord",
            name: "离线旧通道",
            online: false,
            ownershipState: "pending_claim",
            source: {
              ownerMorningID: "mo_old",
              ownerMorningName: "Old-Mac",
              viaMorningID: "",
              connectionState: "disconnected",
              detachedReason: "source_removed",
            },
          },
        ],
        pagination: { has_more_after: false },
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const channel = createRoute({ getParentRoute: () => root, path: "/channels/$channelID", component: () => <h1>Channel</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant, channel]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  const row = await waitFor(() => {
    const el = nav.querySelector('[data-sidebar-channel="ch_det_side"]') as HTMLAnchorElement | null;
    expect(el).toBeTruthy();
    return el!;
  });
  expect(row.getAttribute("href")).toBe("/channels/ch_det_side");
  expect(row.getAttribute("href")).not.toContain("/admin/remotes/mo_old");
  query.clear();
});

it("A2: does not highlight sidebar channel item on /channels/<id>/info while highlighting it on /channels/<id> and /chat/<id>/room", async () => {
  localStorage.clear();
  chooseLocale("zh-Hans");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_alpha", morningID: "mo_local", remote: false, type: "discord", name: "工作 Discord", online: true }],
        pagination: { has_more_after: false },
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const channelRoute = createRoute({ getParentRoute: () => root, path: "/channels/$channelID", component: () => <h1>Channel</h1> });
  const channelInfoRoute = createRoute({ getParentRoute: () => root, path: "/channels/$channelID/info", component: () => <h1>Channel Info</h1> });
  const channelInfoSubRoute = createRoute({ getParentRoute: () => root, path: "/channels/$channelID/info/$section", component: () => <h1>Channel Info Sub</h1> });
  const chatRoomRoute = createRoute({ getParentRoute: () => root, path: "/chat/$channelID/$sessionID", component: () => <h1>Chat Room</h1> });
  const router = createRouter({
    routeTree: root.addChildren([channelRoute, channelInfoRoute, channelInfoSubRoute, chatRoomRoute]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_alpha/info"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const sidebar = within(await screen.findByRole("complementary"));
  const channelLink = await waitFor(() => {
    const el = sidebar.getByRole("navigation", { name: shellText("ShellMainNavigation") }).querySelector('[data-sidebar-channel="ch_alpha"]');
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });

  expect(channelLink.getAttribute("aria-current")).toBeNull();
  expect(channelLink.className).not.toContain("sidebar-active");
  expect(sidebar.getByRole("button", { name: shellText("ShellSettings") }).getAttribute("aria-current")).toBe("page");

  await router.navigate({ href: "/channels/ch_alpha/info/backup" });
  await waitFor(() => {
    expect(channelLink.getAttribute("aria-current")).toBeNull();
    expect(channelLink.className).not.toContain("sidebar-active");
  });

  await router.navigate({ to: "/channels/$channelID", params: { channelID: "ch_alpha" } });
  await waitFor(() => {
    expect(channelLink.getAttribute("aria-current")).toBe("page");
    expect(channelLink.className).toContain("sidebar-active");
  });

  await router.navigate({ to: "/chat/$channelID/$sessionID", params: { channelID: "ch_alpha", sessionID: "room" } });
  await waitFor(() => {
    expect(channelLink.getAttribute("aria-current")).toBe("page");
    expect(channelLink.className).toContain("sidebar-active");
  });
  query.clear();
});

it("M1: does not mark local-conflict pending channel or non-admin Channels fallback active on /channels/<id>/info", async () => {
  localStorage.clear();
  chooseLocale("zh-Hans");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          {
            id: "ch_conflict",
            morningID: "mo_local",
            remote: false,
            type: "discord",
            name: "冲突通道",
            online: false,
            ownershipState: "moved_to_local",
          },
        ],
        pagination: { has_more_after: false },
      });
    }
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const channelsRoute = createRoute({ getParentRoute: () => root, path: "/channels", component: () => <h1>Channels</h1> });
  const channelInfoRoute = createRoute({ getParentRoute: () => root, path: "/channels/$channelID/info", component: () => <h1>Channel Info</h1> });
  const router = createRouter({
    routeTree: root.addChildren([channelsRoute, channelInfoRoute]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_conflict/info"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  const pendingLink = await waitFor(() => {
    const el = nav.querySelector('[data-sidebar-channel="ch_conflict"]');
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });

  expect(pendingLink.getAttribute("aria-current")).toBeNull();
  expect(pendingLink.getAttribute("data-status")).toBeNull();
  expect(pendingLink.className).not.toContain("sidebar-active");

  await router.navigate({ to: "/channels" });
  await waitFor(() => {
    expect(pendingLink.getAttribute("aria-current")).toBe("page");
    expect(pendingLink.className).toContain("sidebar-active");
  });

  cleanup();
  query.clear();

  const nonAdminPrincipal = { kind: "apikey", admin: false, channelPermissions: [] };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok(nonAdminPrincipal);
    return ok({ items: [], pagination: {} });
  });
  const nonAdminQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  nonAdminQuery.setQueryData(["me"], nonAdminPrincipal);
  const nonAdminRouter = createRouter({
    routeTree: root.addChildren([channelsRoute, channelInfoRoute]),
    history: createMemoryHistory({ initialEntries: ["/channels/ch_ro/info"] }),
  });

  render(<QueryClientProvider client={nonAdminQuery}><RouterProvider router={nonAdminRouter} /></QueryClientProvider>);
  const nonAdminNav = await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  const fallbackLink = within(nonAdminNav).getByRole("link", { name: shellText("ShellChannels") });
  expect(fallbackLink.getAttribute("aria-current")).toBeNull();
  expect(fallbackLink.getAttribute("data-status")).toBeNull();
  nonAdminQuery.clear();
});

it("M2: excludes enabled 2-page dev plugin with approvalRequired=true from primary sidebar and shows both pages once approved", async () => {
  localStorage.clear();
  chooseLocale("zh-Hans");
  let devApproved = false;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/plugins") {
      return ok({
        items: [
          {
            name: "two-page-dev",
            enabled: true,
            approvalRequired: !devApproved,
            origin: "dev",
            pinnedPages: ["main", "reports"],
            ui: {
              pages: [
                { id: "main", title: "Dev Main" },
                { id: "reports", title: "Dev Reports" },
              ],
            },
          },
          {
            name: "approved-dev",
            enabled: true,
            approvalRequired: false,
            origin: "dev",
            pinnedPages: ["main"],
            ui: { pages: [{ id: "main", title: "Approved Dev Board" }] },
          },
        ],
      });
    }
    if (path === "/api/v1/views/plugins") return ok({ items: [], sidebarOrder: [] });
    if (path === "/api/v1/plugin-settings") return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
    return ok({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const pluginPage = createRoute({ getParentRoute: () => root, path: "/plugins/$pluginName/$pageID", component: () => <h1>Plugin</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant, pluginPage]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const nav = await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  const extGroup = await within(nav).findByRole("group", { name: shellText("ShellExtensions") });

  expect(within(extGroup).getByRole("link", { name: "Approved Dev Board" })).toBeTruthy();
  expect(within(extGroup).queryByRole("link", { name: "Dev Main" })).toBeNull();
  expect(within(extGroup).queryByRole("link", { name: "Dev Reports" })).toBeNull();

  devApproved = true;
  await query.invalidateQueries({ queryKey: ["plugins"] });
  await waitFor(() => {
    expect(within(extGroup).getByRole("link", { name: "Dev Main" })).toBeTruthy();
    expect(within(extGroup).getByRole("link", { name: "Dev Reports" })).toBeTruthy();
  });
  query.clear();
});
