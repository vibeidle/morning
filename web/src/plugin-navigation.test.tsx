import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { afterEach, expect, it, vi } from "vitest";
import { client, type Schemas } from "@/lib/api";
import { pluginsChinese } from "@/locales/plugins";
import { createAppRouter } from "./router";

vi.mock("@/pages/assistant", () => ({ default: () => <h1>Console</h1> }));
vi.mock("@/pages/channels", () => ({ default: () => <h1>Scoped Channels</h1> }));
vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = (media) => ({ matches: false, media, onchange: null, addListener() {}, removeListener() {}, addEventListener() {}, removeEventListener() {}, dispatchEvent: () => false });
});

const path = "/plugins/local.alpha/board";
const iframeTitle = "local.alpha 插件视图";
const ALPHA_SHA = "a".repeat(64);
const DEFAULT_SHA = "b".repeat(64);
const FIXTURE_SHA = "c".repeat(64);

const pkg = (name: string, ui?: Schemas["http.PluginUISummaryResp"]) => ({
  name, enabled: true, description: "Fixture", version: "1", builtin: false, documents: [], functions: [], ui,
  pinnedPages: ui?.pages?.filter(p => !p.replaces).map(p => p.id),
});
const alpha = pkg("local.alpha", {
  digest: ALPHA_SHA,
  pages: [
    {
      id: "board",
      title: "Alpha Board",
      titles: { "zh-Hans": "Alpha Board" },
      icon: { name: "bar-chart-3" },
    },
    {
      id: "svg-page",
      title: "SVG Page",
      icon: { path: "M4 12h16M12 4v16", viewBox: "0 0 24 24", mode: "stroke" },
    },
  ],
});
const ok = <T,>(data: T) => ({ data: { code: "ok", data }, response: new Response(null) });

let socket: FakeSocket;
class FakeSocket {
  onmessage?: (event: { data: string }) => void;
  constructor() { socket = this; }
  close() {}
  assistantUpdate(status: string) {
    this.onmessage?.({ data: JSON.stringify({ type: "message.updated", source: "/chat/sessions/reply-fixture", data: { status } }) });
  }
}

function setup(admin = true, href = "/") {
  vi.stubGlobal("WebSocket", FakeSocket);
  window.history.replaceState(null, "", href);
  let packages = [
    alpha,
    pkg("local.beta"),
    pkg("local.default", { digest: DEFAULT_SHA, pages: [{ id: "main", title: "local.default" }] }),
    { ...pkg("morning.fixture", { digest: FIXTURE_SHA, pages: [{ id: "main", title: "morning.fixture", icon: { name: "unknown-icon" } }] }), builtin: true },
  ];
  const get = vi.spyOn(client, "GET").mockImplementation(async (endpoint, input?: { params?: { path?: { name?: string } } }) => {
    if (endpoint === "/api/v1/me") return ok({ kind: "apikey", admin, channelPermissions: [] });
    if (endpoint === "/api/v1/plugins") return ok({ items: packages });
    if (endpoint === "/api/v1/plugins/{name}") {
      const target = packages.find(row => row.name === input?.params?.path?.name);
      if (!target) {
        return { data: { code: "not_found", message: "not found" }, response: new Response(null, { status: 404 }) };
      }
      return ok({ ...target, tools: [], permissions: [], hooks: [], tables: [], automationGroups: [], standaloneRules: [], skills: [] });
    }
    if (endpoint === "/api/v1/views/plugins") return ok({ items: [], sidebarOrder: [] });
    if (endpoint === "/api/v1/plugin-settings") return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
    if (endpoint === "/api/v1/plugins/jobs") return ok({ items: [] });
    return ok({});
  });
  const post = vi.spyOn(client, "POST").mockImplementation((async (_endpoint: string, input?: { body?: { name?: string; args?: { op?: string } } }) => {
    const op = input?.body?.args?.op;
    if (op === "uninstall") packages = packages.filter(row => row.name !== alpha.name);
    else packages = packages.map(row => row.name === alpha.name ? { ...row, enabled: op === "enable" } : row);
    return ok({});
  }) as never);
  const remove = vi.spyOn(client, "DELETE").mockImplementation((async (endpoint: string, input?: { params?: { path?: { name?: string } } }) => {
    if (endpoint === "/api/v1/plugins/{name}") {
      const target = input?.params?.path?.name;
      packages = packages.filter(row => row.name !== target);
    }
    return ok({});
  }) as never);
  let latestQuery: QueryClient | null = null;
  const mount = () => {
    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    latestQuery = query;
    return render(<QueryClientProvider client={query}><RouterProvider router={createAppRouter(query)} /></QueryClientProvider>);
  };
  return {
    ...mount(),
    mount,
    get,
    post,
    remove,
    getQueryClient: () => latestQuery!,
    setPackages: (rows: typeof packages) => { packages = rows; },
  };
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.history.replaceState(null, "", "/");
});

it("shows only enabled plugin pages in sidebar order with Lucide and sanitized SVG icons", async () => {
  const host = setup();
  const nav = within(await screen.findByRole("navigation", { name: "主导航" }));
  const entry = await nav.findByRole("link", { name: "Alpha Board" });
  expect(entry.getAttribute("href")).toBe(path);
  expect(entry.querySelector("svg")).not.toBeNull();
  const svgEntry = nav.getByRole("link", { name: "SVG Page" });
  expect(svgEntry.getAttribute("href")).toBe("/plugins/local.alpha/svg-page");
  expect(svgEntry.querySelector('svg[viewBox="0 0 24 24"] path[d="M4 12h16M12 4v16"]')).not.toBeNull();
  for (const fallback of ["local.default", "morning.fixture"]) {
    expect(nav.getByRole("link", { name: fallback }).querySelector(".lucide-puzzle")).not.toBeNull();
  }
  expect(nav.queryByRole("link", { name: "local.beta" })).toBeNull();
  expect(nav.getAllByRole("link").slice(-4).map(link => link.textContent)).toEqual(["Alpha Board", "SVG Page", "local.default", "morning.fixture"]);
  fireEvent.click(entry);
  const frame = await screen.findByTitle(iframeTitle);
  expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
  expect(frame.getAttribute("referrerpolicy")).toBe("no-referrer");
  expect(frame.getAttribute("src")).toBe(`/api/v1/views/plugin/local.alpha/board/${ALPHA_SHA}?scheme=light`);
  expect(window.location.pathname).toBe(path);
  expect(screen.queryByRole("button", { name: "打开视图" })).toBeNull();
  expect(host.post).not.toHaveBeenCalled();
  host.unmount();
  expect(host.remove).not.toHaveBeenCalled();
  host.mount();
  expect((await screen.findByTitle(iframeTitle)).getAttribute("src")).toBe(`/api/v1/views/plugin/local.alpha/board/${ALPHA_SHA}?scheme=light`);
  fireEvent.click(screen.getByRole("button", { name: "插件" }));
  await screen.findByRole("button", { name: "local.alpha" });
  const pooled = screen.getByTitle(iframeTitle);
  expect(pooled.closest("[data-plugin-active='false']")).not.toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "local.alpha" }));
  fireEvent.keyDown(await screen.findByRole("button", { name: pluginsChinese.MoreActions }), { key: "ArrowDown" });
  fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "打开页面" }));
  expect((await screen.findByTitle(iframeTitle)).getAttribute("src")).toBe(`/api/v1/views/plugin/local.alpha/board/${ALPHA_SHA}?scheme=light`);
  expect(screen.getByTitle(iframeTitle).closest("[data-plugin-active='true']")).not.toBeNull();
  expect(window.location.pathname).toBe(path);
});

it("refreshes the sidebar after assistant completion and lifecycle mutations", async () => {
  const host = setup(true, "/settings/plugins");
  const nav = within(await screen.findByRole("navigation", { name: "主导航" }));
  await nav.findByRole("link", { name: "Alpha Board" });
  host.setPackages([pkg(alpha.name, { digest: ALPHA_SHA, pages: [{ id: "board", title: "🌱".repeat(65) }] })]);
  act(() => socket.assistantUpdate("succeeded"));
  await nav.findByRole("link", { name: "🌱".repeat(63) + "…" });
  host.setPackages([alpha]);
  act(() => socket.assistantUpdate("succeeded"));
  await nav.findByRole("link", { name: "Alpha Board" });

  fireEvent.click(await screen.findByRole("switch", { name: "启用 local.alpha" }));
  await waitFor(() => expect(nav.queryByRole("link", { name: "Alpha Board" })).toBeNull());

  fireEvent.click(screen.getByRole("switch", { name: "启用 local.alpha" }));
  await waitFor(() => expect(nav.queryByRole("link", { name: "Alpha Board" })).not.toBeNull());

  fireEvent.click(screen.getByRole("button", { name: "local.alpha" }));
  fireEvent.keyDown(await screen.findByRole("button", { name: pluginsChinese.MoreActions }), { key: "ArrowDown" });
  fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "卸载" }));
  fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "卸载" }));
  await waitFor(() => expect(nav.queryByRole("link", { name: "Alpha Board" })).toBeNull());
});

it("tears down the view and shows unavailable error when the package is disabled", async () => {
  const host = setup(true, path);
  await screen.findByTitle(iframeTitle);
  host.setPackages([{ ...alpha, enabled: false }]);
  await act(async () => {
    await host.getQueryClient().refetchQueries({ queryKey: ["plugins", true] });
  });
  expect((await screen.findByRole("alert")).textContent).toBe(pluginsChinese.ViewUnavailable);
  expect(screen.queryByTitle(iframeTitle)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: pluginsChinese.Reopen }));
  expect((await screen.findByRole("alert")).textContent).toBe(pluginsChinese.ViewUnavailable);
  expect(screen.queryByTitle(iframeTitle)).toBeNull();
});

it("does not fetch or expose any plugin navigation or view to a scoped key", async () => {
  const { get, post } = setup(false, path);
  await screen.findByRole("heading", { name: "Scoped Channels" });
  expect(window.location.pathname).toBe("/channels");
  expect(within(screen.getByRole("navigation", { name: "主导航" })).queryByRole("link", { name: "Alpha Board" })).toBeNull();
  expect(get).not.toHaveBeenCalledWith("/api/v1/plugins", expect.anything());
  expect(post).not.toHaveBeenCalled();
});

it("hides the Plugins sidebar group when no plugin pages are pinned and omits the /plugins management link", async () => {
  const host = setup(true, "/");
  const nav = within(await screen.findByRole("navigation", { name: "主导航" }));
  const groupWithPinned = await nav.findByRole("group", { name: "插件" });
  expect(within(groupWithPinned).getByRole("link", { name: "Alpha Board" })).toBeTruthy();
  expect(within(groupWithPinned).queryByRole("link", { name: "插件" })).toBeNull();

  host.setPackages([]);
  await act(async () => {
    await host.getQueryClient().refetchQueries({ queryKey: ["plugins", true] });
  });
  await waitFor(() => expect(nav.queryByRole("group", { name: "插件" })).toBeNull());
});

it("M6: hides empty Plugins sidebar group for non-admin with 0 pinned pages while allowing direct read-only /plugins view without admin calls", async () => {
  vi.stubGlobal("WebSocket", FakeSocket);
  window.history.replaceState(null, "", "/plugins");
  const get = vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
    if (endpoint === "/api/v1/me") {
      return ok({ kind: "apikey", admin: false, workspaceRead: true, channelPermissions: [] });
    }
    if (endpoint === "/api/v1/views/plugins") {
      return ok({
        items: [
          {
            name: "ws-shared-app",
            description: "Shared workspace plugin",
            version: "2.0.0",
            execution: "sandboxed-ui",
            visibility: "workspace",
            origin: "installed",
            pinnedPages: [],
            ui: {
              digest: ALPHA_SHA,
              pages: [{ id: "main", title: "Shared Board" }],
            },
          },
        ],
      });
    }
    if (endpoint === "/api/v1/channels") return ok({ items: [] });
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={createAppRouter(query)} />
    </QueryClientProvider>,
  );

  const nav = within(await screen.findByRole("navigation", { name: "主导航" }));
  expect(await screen.findByText("ws-shared-app")).toBeTruthy();
  expect(screen.getByText("Shared workspace plugin")).toBeTruthy();
  expect(screen.getByRole("button", { name: "打开视图：ws-shared-app" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: pluginsChinese.Install })).toBeNull();
  expect(nav.queryByRole("group", { name: "插件" })).toBeNull();

  expect(get).not.toHaveBeenCalledWith("/api/v1/plugins", expect.anything());
  expect(get).not.toHaveBeenCalledWith("/api/v1/plugins/unregistered", expect.anything());
  expect(get).not.toHaveBeenCalledWith("/api/v1/plugins/jobs", expect.anything());
});
