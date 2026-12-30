import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useState, useSyncExternalStore } from "react";
import { MessageChannel } from "node:worker_threads";
import { client } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese } from "@/locales/plugins";
import PluginsPage, { PluginViewPage } from "./plugins";
import { WorkspaceSearch } from "./workspace";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({ matches: query.includes("reduce"), media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});
const route = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  const state = {
    searchStr: "",
    setSearch(next: string) {
      state.searchStr = next;
      for (const listener of listeners) listener();
    },
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    navigate: vi.fn((target?: { href?: string }) => {
      if (!target?.href) return;
      const queryIndex = target.href.indexOf("?");
      state.setSearch(queryIndex >= 0 ? target.href.slice(queryIndex) : "");
    }),
  };
  return state;
});
vi.mock("@tanstack/react-router", async (original) => ({
  ...await original<typeof import("@tanstack/react-router")>(),
  useLocation: () => ({ searchStr: useSyncExternalStore(route.subscribe, () => route.searchStr) }),
  useNavigate: () => route.navigate,
  useParams: () => ({ pluginName: "local.demo", pageID: "main" }),
}));
vi.mock("@/lib/auth", () => ({ useSession: () => ({ isAdmin: true }) }));
const DIGEST_1 = "1".repeat(64);
const DIGEST_2 = "2".repeat(64);
const ok = <T,>(data: T) => ({ data: { code: "ok", data }, response: new Response(null) });
const pkg = {
  name: "local.demo",
  description: "Demo package",
  version: "1.0.0",
  enabled: true,
  builtin: false,
  ui: { digest: DIGEST_1, pages: [{ id: "main", title: "Demo Board" }] },
  tools: [],
  documents: ["guide.md"],
};
const setup = (view: React.ReactNode, queries = new QueryClient({ defaultOptions: { queries: { retry: false } } })) =>
  render(<QueryClientProvider client={queries}>{view}</QueryClientProvider>);

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  route.navigate.mockClear();
  route.searchStr = "";
});

function connectPluginView(source: Window | null) {
  const { port1, port2 } = new MessageChannel();
  const handshake = new MessageEvent("message", { source, data: { type: "morning-plugin-connect" } });
  Object.defineProperty(handshake, "ports", { value: [port1] });
  window.dispatchEvent(handshake);
  return {
    exchange(message: object) {
      const reply = new Promise(resolve => port2.once("message", resolve));
      port2.postMessage(message);
      return reply;
    },
    port: port2,
    close() { port1.close(); port2.close(); },
  };
}

it("admits only the actual frame and rejects identity claims and generic API requests without preflight", async () => {
  let revoked = false;
  const get = vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/plugins") return ok({ items: [pkg] });
    return ok(null);
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async path => {
    if (path === "/api/v1/views/plugin/{name}/call") {
      return revoked
        ? { error: { message: "View revoked" }, response: new Response(null, { status: 403 }) }
        : ok({ output: '{"label":"fixture"}' });
    }
    return ok({});
  });
  setup(<PluginViewPage />);
  const frame = await screen.findByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" }));
  expect(frame.getAttribute("src")).toBe(`/api/v1/views/plugin/local.demo/main/${DIGEST_1}?scheme=light`);
  const foreign = connectPluginView(window);
  const channel = connectPluginView(frame.contentWindow);
  try {
    const call = { op: "call", name: "echo", args: { label: "fixture" } };
    expect(await Promise.race([foreign.exchange({ ...call, id: "foreign" }), channel.exchange({ ...call, id: "allowed" })]))
      .toMatchObject({ id: "allowed", value: { label: "fixture" } });
    expect(get).toHaveBeenCalledTimes(2);
    expect(get).toHaveBeenCalledWith("/api/v1/plugins", { params: { query: { management: true } } });
    expect(get).toHaveBeenCalledWith("/api/v1/views/plugin/{name}/config", { params: { path: { name: "local.demo" } } });
    expect(post).toHaveBeenLastCalledWith(
      "/api/v1/views/plugin/{name}/call",
      expect.objectContaining({
        params: { path: { name: "local.demo" } },
        body: { name: "echo", args: { label: "fixture" } },
        headers: { "X-Morning-View": "plugin:local.demo" },
        parseAs: "arrayBuffer",
      }),
    );
    post.mockClear();
    for (const claim of [{ package: "fixture.other" }, { principal: "fixture.other" }]) {
      const id = Object.keys(claim)[0];
      expect(await channel.exchange({ ...call, ...claim, id })).toMatchObject({ id, error: expect.any(String) });
    }
    expect(await channel.exchange({ id: "raw", op: "request", args: { path: "/api/v1/me" } })).toMatchObject({ id: "raw", error: expect.any(String) });
    expect(post).not.toHaveBeenCalled();
    revoked = true;
    expect(await channel.exchange({ ...call, id: "revoked" })).toMatchObject({ id: "revoked", error: "View revoked", status: 403 });
  } finally {
    foreign.close(); channel.close();
  }
});

it.each(["reload", "close"])("closes the old channel on iframe %s without replaying a call", async action => {
  vi.spyOn(client, "GET").mockImplementation(async path => path === "/api/v1/plugins" ? ok({ items: [pkg] }) : ok(null));
  const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ output: '"fixture"' }) as never);
  const remove = vi.spyOn(client, "DELETE").mockResolvedValue(ok(null) as never);
  const view = setup(<PluginViewPage />);
  const frame = await screen.findByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" }));
  const channel = connectPluginView(frame.contentWindow);
  try {
    fireEvent.load(frame);
    expect(await channel.exchange({ id: "initial", op: "call", name: "echo" })).toMatchObject({ value: "fixture" });
    post.mockClear();
    const closed = new Promise(resolve => channel.port.once("close", resolve));
    if (action === "reload") fireEvent.load(frame);
    else view.unmount();
    expect(screen.queryByTitle(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" }))).toBeNull();
    await closed;
    channel.port.postMessage({ id: "stale", op: "call", name: "echo" });
    expect(remove).not.toHaveBeenCalled();
    expect(post).not.toHaveBeenCalled();
  } finally {
    channel.close();
  }
});

it("shows orthogonal hasUpdate badge when plugin view digest changes and reloads on click", async () => {
  let currentDigest = DIGEST_1;
  vi.spyOn(client, "GET").mockImplementation(async path =>
    path === "/api/v1/plugins" ? ok({ items: [{ ...pkg, ui: { digest: currentDigest, pages: [{ id: "main", title: "Demo Board" }] } }] }) : ok(null),
  );
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  setup(<PluginViewPage />, queries);
  const frame = await screen.findByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" }));
  expect(frame.getAttribute("src")).toBe(`/api/v1/views/plugin/local.demo/main/${DIGEST_1}?scheme=light`);
  expect(screen.queryByText(pluginsChinese.ViewUpdateAvailable)).toBeNull();

  currentDigest = DIGEST_2;
  await act(async () => { await queries.refetchQueries({ queryKey: ["plugins", true] }); });
  expect(await screen.findByText(pluginsChinese.ViewUpdateAvailable)).toBeTruthy();
  expect(screen.getByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" })).getAttribute("src"))
    .toBe(`/api/v1/views/plugin/local.demo/main/${DIGEST_1}?scheme=light`);

  fireEvent.click(screen.getByRole("button", { name: pluginsChinese.Reload }));
  await waitFor(() => {
    expect(screen.getByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" })).getAttribute("src"))
      .toBe(`/api/v1/views/plugin/local.demo/main/${DIGEST_2}?scheme=light`);
    expect(screen.queryByText(pluginsChinese.ViewUpdateAvailable)).toBeNull();
  });
});

it("renders settings container width in PluginsPage and wires ui.setHeader actions in PluginViewPage", async () => {
  const pkgWithCaps = { ...pkg, permissions: ["exec"], riskLevel: "elevated", ui: { digest: DIGEST_1, pages: [{ id: "main", title: "Demo Board" }] } };
  vi.spyOn(client, "GET").mockImplementation(async path => path === "/api/v1/plugins" ? ok({ items: [pkgWithCaps] }) : ok({ items: [] }));
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const pageView = setup(<PluginsPage />, queries);
  expect(pageView.container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(pageView.container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
  const table = await screen.findByRole("table");
  const headers = within(table).getAllByRole("columnheader").map((th) => th.textContent?.trim());
  expect(headers).toEqual([
    pluginsChinese.ColName,
    pluginsChinese.ColVersionSource,
    pluginsChinese.ColEnabled,
    pluginsChinese.ColSettings,
  ]);
  expect(within(table).queryByText(pluginsChinese.RiskElevated)).toBeNull();
  pageView.unmount();

  setup(<PluginViewPage />, queries);
  const frame = await screen.findByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" }));
  expect(screen.queryByRole("button", { name: pluginsChinese.PinToSidebar })).toBeNull();
  expect(screen.queryByRole("button", { name: /从一级菜单移除|Unpin from sidebar/ })).toBeNull();
  const channel = connectPluginView(frame.contentWindow);
  try {
    await channel.exchange({ id: "r1", op: "ready" });
    await channel.exchange({
      id: "h1",
      op: "ui.setHeader",
      header: {
        title: "Sub View",
        crumbs: [{ id: "tab-1", label: "Settings" }],
        badges: [{ tone: "warning", label: "Offline" }],
        actions: [{ id: "refresh", label: "Refresh now", icon: "refresh" }],
      },
    });
    expect(await screen.findByText("Sub View")).toBeTruthy();
    expect(screen.getByText("Demo Board")).toBeTruthy();
    expect(screen.getByText("Settings")).toBeTruthy();
    expect(screen.getByText("Offline")).toBeTruthy();
    const actionReply = new Promise(resolve => channel.port.once("message", resolve));
    fireEvent.click(screen.getByRole("button", { name: "Refresh now" }));
    expect(await actionReply).toMatchObject({ type: "morning-plugin", event: "ui.action", value: { kind: "action", id: "refresh" } });
  } finally {
    channel.close();
  }
});

it("resolves a plugin content-search match to the standalone plugin detail route", async () => {
  vi.spyOn(client, "POST").mockImplementation(async (path) =>
    path === "/api/v1/workspace/search"
      ? ok({
          items: [
            {
              kind: "plugin",
              title: "local.demo/guide.md",
              reference: "morning://plugins/local.demo/docs/guide.md",
              hits: [{ field: "body", snippet: "Matched guide" }],
            },
          ],
          pagination: {},
        })
      : ok({}),
  );
  let targetLocation = "";
  function View() {
    const [location, setLocation] = useState("");
    targetLocation = location;
    if (!location) return <WorkspaceSearch navigate={setLocation} />;
    return <div data-navigated={location} />;
  }
  setup(<View />);
  fireEvent.change(screen.getByRole("textbox", { name: "搜索文本" }), { target: { value: "Matched guide" } });
  fireEvent.click(screen.getByRole("button", { name: "搜索" }));
  fireEvent.click(await screen.findByRole("button", { name: "打开命中位置" }));
  await waitFor(() => expect(targetLocation).toBe("/settings/plugins/installed/local.demo?tab=intro&doc=guide.md"));
});

it("restores generic subpath and params into morning.context on initial load and updates on history navigation", async () => {
  route.setSearch("?subpath=reports%2Fweekly&page=2&tab=summary");
  vi.spyOn(client, "GET").mockImplementation(async (path) =>
    path === "/api/v1/plugins" ? ok({ items: [pkg] }) : ok({ items: [] }),
  );
  setup(<PluginViewPage />);
  const frame = await screen.findByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" }));
  const channel = connectPluginView(frame.contentWindow);
  try {
    const ready = await channel.exchange({ id: "r1", op: "ready" }) as { value?: { context?: Record<string, unknown> } };
    expect(ready.value?.context).toMatchObject({
      slot: "page",
      subpath: "reports/weekly",
      params: { page: "2", tab: "summary" },
    });

    const contextEvent = new Promise(resolve => channel.port.once("message", resolve));
    act(() => {
      route.setSearch("?subpath=reports%2Fmonthly&page=3");
    });
    expect(await contextEvent).toMatchObject({
      type: "morning-plugin",
      event: "context",
      value: expect.objectContaining({
        subpath: "reports/monthly",
        params: { page: "3" },
      }),
    });
  } finally {
    channel.close();
  }
});

it("omits sidebar pin/unpin buttons from standalone plugin page and board page headers", async () => {
  const pinnedPkg = {
    ...pkg,
    pinnedPages: ["main"],
    ui: { digest: DIGEST_1, pages: [{ id: "main", title: "Pinned View" }] },
  };
  vi.spyOn(client, "GET").mockImplementation(async (path) =>
    path === "/api/v1/plugins" ? ok({ items: [pinnedPkg] }) : ok({ items: [] }),
  );
  const view = setup(<PluginViewPage />);
  await screen.findByTitle<HTMLIFrameElement>(formatMessage(pluginsChinese.ViewTitle, { name: "local.demo" }));
  expect(screen.queryByRole("button", { name: pluginsChinese.PinToSidebar })).toBeNull();
  expect(screen.queryByRole("button", { name: /从一级菜单移除|Unpin from sidebar/ })).toBeNull();
  view.unmount();

  const boardPkg = {
    ...pkg,
    pinnedPages: ["main"],
    ui: { digest: DIGEST_1, pages: [{ id: "main", title: "Board View", board: "board.json" }] },
  };
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/plugins") return ok({ items: [boardPkg] });
    if (path === "/api/v1/plugins/{name}/boards/{pageID}") {
      return ok({
        package: "local.demo",
        pageID: "main",
        origin: "local",
        editable: true,
        digest: DIGEST_1,
        board: { version: 1, widgets: [] },
        resolvedBoard: { version: 1, widgets: [] },
      });
    }
    return ok({ items: [] });
  });
  setup(<PluginViewPage />);
  await screen.findByText("Board View");
  expect(screen.queryByRole("button", { name: pluginsChinese.PinToSidebar })).toBeNull();
  expect(screen.queryByRole("button", { name: /从一级菜单移除|Unpin from sidebar/ })).toBeNull();
});

it("streamlines installed plugins table to 4 calm columns with inline blocking hints, update hints, switch dialogs, and settings navigation", async () => {
  const normalEnabled = {
    ...pkg,
    name: "telegram",
    title: "Telegram",
    description: "Hidden noisy description",
    version: "0.0.1",
    origin: "installed" as const,
    source: { spec: "github:vibeidle/morning-plugin-telegram", revision: "v0.0.1", installedAt: "2026-12-21T10:08:00Z" },
    enabled: true,
    riskLevel: "elevated" as const,
    permissions: ["exec"],
  };
  const normalDisabled = {
    ...pkg,
    name: "night",
    title: "night",
    description: "Disabled quiet plugin",
    version: "0.0.3",
    origin: "local" as const,
    enabled: false,
    approvedBy: "admin",
  };
  const updatable = {
    ...pkg,
    name: "notes",
    title: "Notes Archiver",
    version: "1.4.2",
    origin: "installed" as const,
    source: { spec: "npm:@morning/notes", revision: "1.4.2", installedAt: "2026-12-21T10:08:00Z" },
    update: { state: "available" as const, current: "1.4.2", revision: "1.5.0", approvalRequired: false },
    enabled: true,
  };
  const broken = {
    ...pkg,
    name: "douyin",
    title: "抖音",
    version: "0.0.2",
    enabled: false,
    loadError: "Invalid plugin.json",
  };
  const pendingApproval = {
    ...pkg,
    name: "pipeline",
    title: "Pipeline Helper",
    version: "0.9.0",
    enabled: false,
    approvalRequired: true,
    digest: DIGEST_1,
  };
  const needsCfg = {
    ...pkg,
    name: "kb-sync",
    title: "KB Sync",
    version: "2.3.1",
    enabled: true,
    needsConfig: true,
  };

  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/plugins") {
      return ok({ items: [normalEnabled, normalDisabled, updatable, broken, pendingApproval, needsCfg] });
    }
    return ok({ items: [] });
  });

  setup(<PluginsPage />);
  const table = await screen.findByRole("table");
  const headers = within(table).getAllByRole("columnheader").map((th) => th.textContent?.trim());
  expect(headers).toEqual([
    pluginsChinese.ColName,
    pluginsChinese.ColVersionSource,
    pluginsChinese.ColEnabled,
    pluginsChinese.ColSettings,
  ]);

  expect(within(table).queryByText(pluginsChinese.ColRisk)).toBeNull();
  expect(within(table).queryByText(pluginsChinese.ColStatus)).toBeNull();
  expect(within(table).queryByText(pluginsChinese.ColPrimaryMenu)).toBeNull();
  expect(within(table).queryByText(pluginsChinese.RiskElevated)).toBeNull();
  expect(within(table).queryByText(pluginsChinese.StatusUpToDate)).toBeNull();
  expect(within(table).queryByText(pluginsChinese.StatusDisabled)).toBeNull();
  expect(within(table).queryByText("Hidden noisy description")).toBeNull();

  expect(within(table).getByText(pluginsChinese.StatusLoadFailed)).toBeTruthy();
  expect(within(table).getByText(pluginsChinese.StatusPendingApproval)).toBeTruthy();
  expect(within(table).getByText(pluginsChinese.StatusMissingConfig)).toBeTruthy();

  expect(within(table).getByText(formatMessage(pluginsChinese.StatusUpdateAvailable, { version: "1.5.0" }))).toBeTruthy();

  const rows = within(table).getAllByRole("row").slice(1);
  fireEvent.click(within(rows[0]!).getByRole("button", { name: pluginsChinese.ColSettings }));
  expect(route.navigate).toHaveBeenCalledWith({
    to: "/settings/plugins/installed/$name",
    params: { name: "telegram" },
    search: {},
  });

  fireEvent.click(within(table).getByRole("switch", { name: formatMessage(pluginsChinese.EnablePluginLabel, { name: "pipeline" }) }));
  expect(await screen.findByRole("dialog")).toBeTruthy();
});
