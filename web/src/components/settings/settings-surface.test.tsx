// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { AppLayout } from "@/components/layout/app-layout";
import { Page, PageHeader } from "@/components/layout/page";
import { ChannelsPanel } from "@/components/settings/channels-panel";
import { SettingsShell } from "@/components/settings/settings-surface";
import { LibraryShell } from "@/components/library/library-shell";
import { TooltipProvider } from "@/components/ui/menu";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/library";
import { toast } from "sonner";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

function stubMedia(matches: (query: string) => boolean) {
  window.matchMedia = ((media: string) => ({
    matches: matches(media),
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
}

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;

beforeEach(() => {
  chooseLocale("en");
  stubMedia(query => query.includes("min-width: 720px") || query.includes("min-width: 960px"));
});

afterEach(() => {
  cleanup();
  delete window.morningBridge;
  delete window.mygo;
  chooseLocale("");
  localStorage.clear();
  vi.restoreAllMocks();
});

it("shows keyboard shortcuts and API documentation in the desktop More menu and opens API docs externally", async () => {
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
  const call = vi.fn().mockRejectedValue(new Error("browser is unavailable"));
  Object.defineProperty(window, "mygo", { configurable: true, value: { call } });
  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-id");

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    return reply({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><TooltipProvider><RouterProvider router={router} /></TooltipProvider></QueryClientProvider>);
  const primarySidebar = within(await screen.findByRole("complementary"));
  expect(primarySidebar.queryByRole("button", { name: shellText("ShellKeyboardShortcuts") })).toBeNull();
  fireEvent.pointerDown(primarySidebar.getByRole("button", { name: shellText("ShellMore") }), { button: 0, ctrlKey: false, pointerType: "mouse" });

  const shortcutsItem = await screen.findByRole("menuitem", { name: new RegExp(`^${shellText("ShellKeyboardShortcuts")}$`) });
  const docsItem = screen.getByRole("menuitem", { name: shellText("ShellAPIDocs") });
  expect(screen.getAllByRole("menuitem")).toEqual([shortcutsItem, docsItem]);
  expect(screen.queryByRole("menuitem", { name: shellText("ShellLogout") })).toBeNull();
  expect(screen.queryByText("API Key")).toBeNull();
  expect(screen.queryByText(shellText("ShellAdministrator"))).toBeNull();

  fireEvent.click(docsItem);
  await vi.waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.OpenAPIDocs"));
  await vi.waitFor(() => expect(toastError).toHaveBeenCalledWith("browser is unavailable"));
});

it("opens the Settings library via Cmd+, and navigates Channels + to Channel settings", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/system-settings") return reply({ version: "0.1.0", restartRequired: false, jwtConfigured: true, lanSharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "" } });
    if (path === "/api/v1/settings") return reply({ defaultModelID: "" });
    if (path === "/api/v1/local-agents") {
      return reply({
        items: [
          { agent: "claude", channelType: "claude-code", title: "Claude Code", supported: true, available: true, sourcePath: "/tmp/.claude", enabled: false, online: false, processState: "stopped", channelID: "ch_claude" },
          { agent: "codex", channelType: "codex", title: "Codex", supported: true, available: false, sourcePath: "/tmp/.codex", enabled: false, online: false, processState: "stopped" },
          { agent: "pi", channelType: "pi", title: "Pi", supported: true, available: false, sourcePath: "/tmp/.pi", enabled: false, online: false, processState: "stopped" },
          { agent: "agy", channelType: "antigravity", title: "Antigravity", supported: true, available: false, sourcePath: "/tmp/.gemini/antigravity-cli", enabled: false, online: false, processState: "stopped" },
        ],
      });
    }
    if (path === "/api/v1/channels") {
      return reply({
        items: [
          { id: "ch_1", type: "slack", name: "Team Slack", online: true },
          { id: "ch_claude", type: "claude-code", name: "Claude Code", online: false, disabled: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/outbox") return reply({ items: [{ id: "out_1" }], pagination: {}, total: 2 });
    if (path === "/api/v1/attention") return reply({ counts: { all: 2, outbox: 2, action: 0, question: 0, attention: 0 }, truncated: false, items: [] });
    if (path === "/api/v1/plugins") return reply({ items: [] });
    if (path === "/api/v1/plugins/jobs") return reply({ items: [] });
    if (path === "/api/v1/tools") return reply({ items: [], pagination: {} });
    if (path === "/api/v1/chat/config") return reply({ modelID: "", recentMessages: 20, maxSteps: 16, timeoutSeconds: 1800 });
    return reply({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const channels = createRoute({ getParentRoute: () => root, path: "/channels/$channelID", component: () => <h1>Channel</h1> });
  const settings = createRoute({ getParentRoute: () => root, id: "settings", component: SettingsShell });
  const system = createRoute({ getParentRoute: () => settings, path: "/admin/system", component: () => <Page><PageHeader title="General & appearance" /><div role="radiogroup" aria-label={shellText("ShellAppearance")}>Appearance</div></Page> });
  const channelsSettings = createRoute({ getParentRoute: () => settings, path: "/channels", component: () => <Page><PageHeader title="Channels" /><ChannelsPanel /></Page> });
  const router = createRouter({
    routeTree: root.addChildren([assistant, channels, settings.addChildren([system, channelsSettings])]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><TooltipProvider><RouterProvider router={router} /></TooltipProvider></QueryClientProvider>);
  const nav = within(await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") }));
  expect(await nav.findByText("2")).toBeTruthy();
  expect((await nav.findByRole("link", { name: "Team Slack" })).getAttribute("href")).toBe("/channels/ch_1");
  expect(nav.queryByRole("link", { name: "Claude Code" })).toBeNull();

  fireEvent.keyDown(window, { key: ",", metaKey: true });
  const settingsAside = await screen.findByRole("complementary", { name: shellText("ShellSettings") });
  expect(settingsAside.className).toContain("w-subnav");
  expect(settingsAside.className).toContain("border-border-subtle");
  const settingsNav = within(settingsAside);
  expect(settingsNav.getByRole("link", { name: "General" }).className).toContain("text-xs");
  fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
  expect(screen.queryByRole("complementary", { name: shellText("ShellSettings") })).toBeNull();
  expect(localStorage.getItem("morning-settings-sidebar-open")).toBe("false");
  fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
  expect(await screen.findByRole("complementary", { name: shellText("ShellSettings") })).toBeTruthy();
  expect(localStorage.getItem("morning-settings-sidebar-open")).toBe("true");
  expect(settingsNav.getAllByRole("link").map(el => el.textContent)).toEqual([
    "General", "Channels", "Storage", "Models", "About",
  ]);
  expect(settingsNav.getAllByRole("button").map(el => el.textContent)).toEqual([
    "Network", "Tools & skills", "Plugins", "Alerts & notifications",
  ]);
  expect(settingsNav.queryByText("Security & storage")).toBeNull();
  expect(settingsNav.queryByText("Signing keys")).toBeNull();
  expect(screen.queryByRole("tablist")).toBeNull();
  expect(screen.getByRole("radiogroup", { name: shellText("ShellAppearance") })).toBeTruthy();

  fireEvent.click(nav.getByRole("button", { name: shellText("ShellAddChannel") }));
  expect(await screen.findByRole("heading", { name: "Channels" })).toBeTruthy();
  expect(await screen.findByText("Codex")).toBeTruthy();
  expect(screen.getByText("Pi")).toBeTruthy();
  expect(screen.queryByText("OpenCode")).toBeNull();

  const primarySidebar = within(screen.getAllByRole("complementary")[0]);
  expect(primarySidebar.queryByRole("button", { name: /Instance menu/ })).toBeNull();
  expect(primarySidebar.queryByRole("button", { name: shellText("ShellKeyboardShortcuts") })).toBeNull();
  const settingsButton = primarySidebar.getByRole("button", { name: new RegExp(`^${shellText("ShellSettings")}$`) });
  expect(settingsButton.textContent).toBe("");
  expect(settingsButton.querySelector("kbd")).toBeNull();
  fireEvent.pointerDown(primarySidebar.getByRole("button", { name: new RegExp(`^${shellText("ShellMore")}$`) }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  expect(await screen.findByRole("menuitem", { name: new RegExp(`^${shellText("ShellKeyboardShortcuts")}$`) })).toBeTruthy();
  expect(screen.getByRole("menuitem", { name: new RegExp(`^${shellText("ShellAPIDocs")}$`) })).toBeTruthy();
  expect(screen.getByRole("menuitem", { name: new RegExp(`^${shellText("ShellLogout")}$`) })).toBeTruthy();
});

it("opens QuickOpen with zero /library/files network requests on empty query", async () => {
  localStorage.setItem("morning-library-recent", JSON.stringify([
    { id: "node_doc", path: "/Notes/Spec.md", name: "Spec", kind: "document" },
  ]));
  const get = vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    return reply({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const assistant = createRoute({ getParentRoute: () => root, path: "/assistant", component: () => <h1>Chat</h1> });
  const router = createRouter({
    routeTree: root.addChildren([assistant]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });

  render(<QueryClientProvider client={query}><TooltipProvider><RouterProvider router={router} /></TooltipProvider></QueryClientProvider>);
  await screen.findByRole("navigation", { name: shellText("ShellMainNavigation") });
  get.mockClear();

  fireEvent.keyDown(window, { key: "k", metaKey: true });
  const dialog = within(await screen.findByRole("dialog", { name: shellText("ShellQuickOpenTitle") }));
  expect(dialog.getByRole("option", { name: /Spec/ })).toBeTruthy();
  expect(get.mock.calls.filter(call => String(call[0]).includes("/library/files"))).toHaveLength(0);
});

it("anchors Files & attachments at the bottom of LibraryShell and collapses below 960px", async () => {
  stubMedia(query => query.includes("min-width: 720px"));
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path.endsWith("/files/list")) return reply([]);
    return reply({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const root = createRootRoute({ component: AppLayout });
  const libraryLayout = createRoute({ getParentRoute: () => root, id: "library", component: LibraryShell });
  const libraryPage = createRoute({ getParentRoute: () => libraryLayout, path: "/library", component: () => <h1>Library</h1> });
  const uploads = createRoute({ getParentRoute: () => libraryLayout, path: "/uploads", component: () => <h1>Files & attachments</h1> });
  const router = createRouter({
    routeTree: root.addChildren([libraryLayout.addChildren([libraryPage, uploads])]),
    history: createMemoryHistory({ initialEntries: ["/library"] }),
  });

  render(<QueryClientProvider client={query}><TooltipProvider><RouterProvider router={router} /></TooltipProvider></QueryClientProvider>);
  const aside = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
  expect(aside.className).toContain("hidden");
  expect(aside.className).toContain("subnav:flex");
  expect(within(aside).getByRole("link", { name: shellText("ShellFilesAttachments") }).getAttribute("href")).toBe("/uploads");
});

it("renders the 8-category settings accordion in exact order, expands Network and Tools & skills, highlights webhook detail, and hides sidebar for non-admin Channels", async () => {
  const { createAppRouter } = await import("@/router");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/system-settings") return reply({ version: "0.9.0", restartRequired: false, jwtConfigured: true, lanSharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "" } });
    if (path === "/api/v1/settings") return reply({ defaultModelID: "" });
    if (path === "/api/v1/morning") return reply({ id: "mo_1", name: "Morning" });
    if (path === "/api/v1/webhooks/{webhookID}") return reply({ id: "wh_1", url: "https://example.test/hook", status: "enabled", events: [], scope: {}, secret: "whsec_1", delivered24h: 0, delivered24hCapped: false, failed24h: 0, unackedDrops: 0, drops: [] });
    if (path === "/api/v1/webhooks/{webhookID}/calls") return reply({ items: [], pagination: {} });
    return reply({ items: [], pagination: {} });
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const router = createAppRouter(query, createMemoryHistory({ initialEntries: ["/admin/system"] }));
  render(<QueryClientProvider client={query}><TooltipProvider><RouterProvider router={router} /></TooltipProvider></QueryClientProvider>);

  const settingsNav = within(await screen.findByRole("navigation", { name: shellText("ShellSettings") }));
  const topOrder = Array.from(settingsNav.getByRole("link", { name: "General" }).parentElement!.children).map(el => el.textContent?.trim());
  expect(topOrder).toEqual(["General", "Network", "Channels", "Storage", "Models", "Tools & skills", "Plugins", "Alerts & notifications", "About"]);

  fireEvent.click(settingsNav.getByRole("button", { name: "Alerts & notifications" }));
  await vi.waitFor(() => expect(router.state.location.pathname).toBe("/admin/alerts"));
  const alertGroupLinks = settingsNav.getByRole("button", { name: "Alerts & notifications" }).parentElement!.querySelectorAll("a");
  expect(Array.from(alertGroupLinks).map(el => el.textContent)).toEqual(["Alerts", "Notifications"]);
  expect(settingsNav.getByRole("link", { name: "Alerts" }).getAttribute("aria-current")).toBe("page");
  const alertsBreadcrumb = screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") });
  expect(within(alertsBreadcrumb).getByText("Alerts & notifications")).toBeTruthy();

  await router.navigate({ to: "/admin/notifications" });
  await vi.waitFor(() => expect(settingsNav.getByRole("link", { name: "Notifications" }).getAttribute("aria-current")).toBe("page"));
  expect(within(screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") })).getByText("Alerts & notifications")).toBeTruthy();

  fireEvent.click(settingsNav.getByRole("button", { name: "Network" }));
  await vi.waitFor(() => expect(router.state.location.pathname).toBe("/admin/network"));
  const networkLinks = settingsNav.getByRole("button", { name: "Network" }).parentElement!.querySelectorAll("a");
  expect(Array.from(networkLinks).map(el => el.textContent)).toEqual(["Gateway", "API keys", "Remote devices", "Webhooks"]);

  fireEvent.click(settingsNav.getByRole("button", { name: "Tools & skills" }));
  await vi.waitFor(() => expect(router.state.location.pathname).toBe("/ai/tools"));
  const toolLinks = settingsNav.getByRole("button", { name: "Tools & skills" }).parentElement!.querySelectorAll("a");
  expect(Array.from(toolLinks).map(el => el.textContent)).toEqual(["Tools", "MCP Servers", "Skills"]);

  await router.navigate({ to: "/ai/mcp/$serverID", params: { serverID: "mcp_1" } });
  await vi.waitFor(() => expect(settingsNav.getByRole("link", { name: "MCP Servers" }).getAttribute("aria-current")).toBe("page"));

  fireEvent.click(settingsNav.getByRole("button", { name: "Plugins" }));
  await vi.waitFor(() => expect(router.state.location.pathname).toBe("/settings/plugins"));
  const pluginLinks = settingsNav.getByRole("button", { name: "Plugins" }).parentElement!.querySelectorAll("a");
  expect(Array.from(pluginLinks).map(el => el.textContent)).toEqual(["Installed", "Discover", "Global settings"]);

  await router.navigate({ to: "/webhooks/$webhookID", params: { webhookID: "wh_1" } });
  await vi.waitFor(() => expect(settingsNav.getByRole("button", { name: "Network" }).getAttribute("aria-expanded")).toBe("true"));
  expect(settingsNav.getByRole("link", { name: "Webhooks" }).getAttribute("aria-current")).toBe("page");

  await router.navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: "mo_peer" } });
  await vi.waitFor(() => expect(settingsNav.getByRole("link", { name: "Remote devices" }).getAttribute("aria-current")).toBe("page"));

  await router.navigate({ to: "/admin/remotes/new", search: {} });
  await vi.waitFor(() => expect(settingsNav.getByRole("link", { name: "Remote devices" }).getAttribute("aria-current")).toBe("page"));

  await router.navigate({ to: "/admin/apikeys/new", search: {} });
  await vi.waitFor(() => expect(settingsNav.getByRole("link", { name: "API keys" }).getAttribute("aria-current")).toBe("page"));

  await router.navigate({ to: "/admin/storage/new" });
  await vi.waitFor(() => expect(settingsNav.getByRole("link", { name: "Storage" }).getAttribute("aria-current")).toBe("page"));

  await router.navigate({ to: "/ai/models/new" });
  await vi.waitFor(() => expect(settingsNav.getByRole("link", { name: "Models" }).getAttribute("aria-current")).toBe("page"));
  cleanup();
  query.clear();

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: false, channelPermissions: [] });
    return reply({ items: [], pagination: {} });
  });
  const nonAdminQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  nonAdminQuery.setQueryData(["me"], { kind: "apikey", admin: false, channelPermissions: [] });
  const nonAdminRouter = createAppRouter(nonAdminQuery, createMemoryHistory({ initialEntries: ["/channels"] }));
  render(<QueryClientProvider client={nonAdminQuery}><RouterProvider router={nonAdminRouter} /></QueryClientProvider>);
  expect(await screen.findByRole("heading", { level: 1, name: "Channels" })).toBeTruthy();
  expect(screen.queryByRole("navigation", { name: shellText("ShellSettings") })).toBeNull();
  nonAdminQuery.clear();
});

it("applies Page width=\"settings\" (max-w-(--container-settings)) across all 13 settings routes", async () => {
  const { createAppRouter } = await import("@/router");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/system-settings") return reply({ version: "0.9.0", restartRequired: false, jwtConfigured: true, lanSharing: { enabled: false, httpEnabled: true, canToggleHTTP: false, port: 5031, readOnly: false, publicURL: "" } });
    if (path === "/api/v1/settings") return reply({ defaultModelID: "" });
    if (path === "/api/v1/morning") return reply({ id: "mo_1", name: "Morning" });
    if (path === "/api/v1/remotes/{ref}") return reply({ id: "mo_peer", name: "Team Hub", alias: "", local: false, enabled: true, outboundConnected: true, inboundConnected: false, sharedChannelPermissions: [], receivedChannelIDs: [] });
    if (path === "/api/v1/remotes/{ref}/channels") return reply({ items: [] });
    if (path === "/api/v1/channel-claims") return reply({ items: [] });
    if (path === "/api/v1/storage-settings") return reply({ activeStorageID: "" });
    if (path === "/api/v1/webhooks/{webhookID}") return reply({ id: "wh_1", url: "https://example.test/hook", status: "enabled", events: [], scope: {}, secret: "whsec_1", delivered24h: 0, delivered24hCapped: false, failed24h: 0, unackedDrops: 0, drops: [] });
    if (path === "/api/v1/webhooks/{webhookID}/calls") return reply({ items: [], pagination: {} });
    if (path === "/api/v1/chat/config") return reply({ modelID: "", recentMessages: 20, maxSteps: 16, timeoutSeconds: 1800 });
    if (path === "/api/v1/plugin-settings") return reply({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
    if (path === "/api/v1/plugins/catalog") return reply({ version: 1, plugins: [] });
    return reply({ items: [], pagination: {} });
  });

  const routes = [
    "/admin/system",
    "/admin/network",
    "/admin/apikeys",
    "/admin/remotes",
    "/admin/remotes/mo_peer",
    "/webhooks",
    "/webhooks/wh_1",
    "/admin/storage",
    "/channels",
    "/ai/models",
    "/ai/tools",
    "/ai/skills",
    "/settings/plugins",
    "/settings/plugins/discover",
    "/settings/plugins/settings",
    "/admin/about",
  ] as const;

  for (const path of routes) {
    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    query.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
    const router = createAppRouter(query, createMemoryHistory({ initialEntries: [path] }));
    const { container } = render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
    try {
      await vi.waitFor(() => {
        expect(router.state.location.pathname).toBe(path);
        const content = container.querySelector<HTMLElement>("[data-page-content]");
        expect(content, `${path} did not render [data-page-content]`).not.toBeNull();
        expect(content!.classList.contains("max-w-(--container-settings)"), `${path} must use Page width="settings"`).toBe(true);
        expect(content!.classList.contains("max-w-readable"), `${path} must not stay at Page width="readable"`).toBe(false);
      });
    } finally {
      cleanup();
      query.clear();
    }
  }
});
