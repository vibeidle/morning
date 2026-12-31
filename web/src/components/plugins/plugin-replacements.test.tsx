import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { memo } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChannelWorkspace } from "@/components/channel/channel-workspace";
import { PluginViewPoolProvider } from "@/components/plugins/plugin-view-pool";
import { TooltipProvider } from "@/components/ui/menu";
import { DefaultViewBypassBanner, ReplacedPageView } from "@/components/plugins/replaced-page-view";
import { client, type Principal, type Schemas } from "@/lib/api";
import { events } from "@/lib/events";
import { useStatelessView, type ViewTarget } from "@/lib/plugin-session";
import {
  groupAllReplacementCandidates,
  isValidReplacementTarget,
  listReplacementCandidates,
  patchReplacementOrder,
  resolveReplacement,
} from "@/lib/plugin-replacements";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { shellText } from "@/locales/library";
import ChannelDetailPage from "@/pages/channel-detail";
import { PluginViewPage } from "@/pages/plugins";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({
    matches: true,
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
});

class MockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: MockPort;
  closed = false;
  start() {}
  close() {
    this.closed = true;
  }
  postMessage(data: unknown) {
    if (this.closed || !this.peer || this.peer.closed) return;
    this.peer.onmessage?.({ data } as MessageEvent);
  }
}

function makePortPair() {
  const port1 = new MockPort();
  const port2 = new MockPort();
  port1.peer = port2;
  port2.peer = port1;
  return { port1, port2 };
}

const ok = <T,>(data: T) => ({
  data: { code: "ok", data },
  response: new Response(null, { status: 200 }),
});

const sessionState: { user?: Principal; isAdmin: boolean } = {
  user: {
    kind: "local_admin",
    admin: true,
    allChannels: true,
    allChannelsReadOnly: false,
    channelAccess: true,
    morningAccess: true,
    libraryRead: false,
    channelPermissions: [],
  },
  isAdmin: true,
};

vi.mock("@/lib/auth", () => ({
  meKey: ["me"] as const,
  useSession: () => sessionState,
  canReadChannel: () => true,
  canWriteChannel: () => true,
}));

const SHA_A = "a".repeat(64);
const SHA_B = "b".repeat(64);
const CHANNEL_UI_SHA = "c".repeat(64);

function makePlugin(
  name: string,
  sha: string,
  pages: Schemas["http.PluginUIPageResp"][],
  enabled = true,
): Schemas["http.PluginResp"] {
  return {
    name,
    version: "1.0.0",
    enabled,
    builtin: false,
    configurable: false,
    capabilities: ["ui", "replaces"],
    ui: {
      digest: sha,
      pages,
    },
  } as unknown as Schemas["http.PluginResp"];
}

beforeEach(() => {
  vi.restoreAllMocks();
});

afterEach(() => {
  cleanup();
  sessionState.isAdmin = true;
  vi.restoreAllMocks();
});

describe("ui.pages[].replaces closed registry, precedence, and escape hatch", () => {
  it("enforces the closed Host Route ID Registry regex strictly", () => {
    expect(isValidReplacementTarget("channel:discord")).toBe(true);
    expect(isValidReplacementTarget("channel:slack_v2-beta")).toBe(true);
    expect(isValidReplacementTarget("entities")).toBe(true);
    expect(isValidReplacementTarget("library")).toBe(true);
    expect(isValidReplacementTarget("workspace")).toBe(false);

    for (const invalid of [
      "",
      undefined,
      "/assistant",
      "assistant",
      "/plugins",
      "plugins",
      "settings",
      "channels/info",
      "channel:",
      "channel:Discord",
      "channel:foo/bar",
      "entities/ent_1",
      "library/doc",
      "uploads",
    ]) {
      expect(isValidReplacementTarget(invalid)).toBe(false);
    }
  });

  it("enforces admin-only iron rule, server replacementOrder precedence, and instant disable/uninstall fallback", async () => {
    const alpha = makePlugin("alpha-view", SHA_A, [
      { id: "main", title: "Alpha Discord", replaces: "channel:discord" },
      { id: "ent", title: "Alpha Entities", replaces: "entities" },
    ]);
    const beta = makePlugin("beta-view", SHA_B, [
      { id: "main", title: "Beta Discord", replaces: "channel:discord" },
      { id: "ws", title: "Beta Library", replaces: "library" },
    ]);

    expect(resolveReplacement([alpha, beta], "channel:discord", "en", false)).toBeNull();
    expect(resolveReplacement([alpha, beta], "entities", "en", false)).toBeNull();
    expect(resolveReplacement([alpha, beta], "library", "en", false)).toBeNull();
    expect(groupAllReplacementCandidates([alpha, beta], "en", false)).toEqual([]);

    const initial = listReplacementCandidates([beta, alpha], "channel:discord", "en", true, {});
    expect(initial.map((c) => c.key)).toEqual(["alpha-view/main", "beta-view/main"]);
    expect(resolveReplacement([beta, alpha], "channel:discord", "en", true, {})?.pluginName).toBe(
      "alpha-view",
    );
    expect(resolveReplacement([alpha, beta], "entities", "en", true)?.pluginName).toBe("alpha-view");
    expect(resolveReplacement([alpha, beta], "library", "en", true)?.pluginName).toBe("beta-view");

    const patchSpy = vi.spyOn(client, "PATCH").mockResolvedValue(
      ok({
        checkUpdatesEnabled: true,
        defaultAutoUpdate: "manual",
        pinNewPagesDefault: true,
        sidebarOrder: [],
        replacementOrder: { "channel:discord": ["beta-view", "alpha-view"] },
      }) as never,
    );
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const updated = await patchReplacementOrder(qc, "channel:discord", ["beta-view", "alpha-view"]);
    expect(patchSpy).toHaveBeenCalledWith("/api/v1/plugin-settings", {
      body: { replacementOrder: { "channel:discord": ["beta-view", "alpha-view"] } },
    });
    const afterReorder = updated.replacementOrder;
    expect(afterReorder["channel:discord"]).toEqual(["beta-view", "alpha-view"]);
    expect(resolveReplacement([alpha, beta], "channel:discord", "en", true, afterReorder)?.pluginName).toBe(
      "beta-view",
    );

    const betaDisabled = makePlugin("beta-view", SHA_B, [{ id: "main", title: "Beta Discord", replaces: "channel:discord" }], false);
    expect(resolveReplacement([alpha, betaDisabled], "channel:discord", "en", true, afterReorder)?.pluginName).toBe(
      "alpha-view",
    );

    expect(resolveReplacement([], "channel:discord", "en", true, afterReorder)).toBeNull();
  });

  it("renders permanent 44px PageHeader with ? attribution popover and Switch to default view escape hatch", async () => {
    const onSwitchToDefaultView = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const candidate = {
      target: "entities",
      key: "alpha-view/ent",
      pluginName: "alpha-view",
      pageID: "ent",
      digest: SHA_A,
      title: "Alpha Entities",
      ownPageIDs: ["ent"],
      keepAlive: false,
    };

    const root = createRootRoute({
      component: () => (
        <TooltipProvider>
          <ReplacedPageView
            candidate={candidate}
            fallbackTitle="Entities"
            onSwitchToDefaultView={onSwitchToDefaultView}
          />
        </TooltipProvider>
      ),
    });
    const router = createRouter({
      routeTree: root,
      history: createMemoryHistory({ initialEntries: ["/entities"] }),
    });

    const { container } = render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const wrapper = await waitFor(() => {
      const el = container.querySelector('[data-replaced-by="alpha-view"]');
      expect(el).toBeTruthy();
      return el!;
    });
    expect(wrapper.getAttribute("data-replaced-target")).toBe("entities");

    const helpBtn = container.querySelector('button[aria-haspopup="dialog"]') as HTMLButtonElement;
    expect(helpBtn).toBeTruthy();

    fireEvent.click(helpBtn);

    expect(await screen.findByText(formatMessage(pt("ProvidedBy"), { name: "alpha-view" }))).toBeTruthy();
    const switchBtn = screen.getByRole("button", { name: pt("SwitchToDefaultView") });
    fireEvent.click(switchBtn);
    expect(onSwitchToDefaultView).toHaveBeenCalledTimes(1);
  });

  it("renders DefaultViewBypassBanner allowing return to plugin view from ?defaultView=1", () => {
    const onSwitchBack = vi.fn();
    render(<DefaultViewBypassBanner pluginName="alpha-view" onSwitchBack={onSwitchBack} />);
    expect(screen.getByText(formatMessage(pt("UsingDefaultView"), { name: "alpha-view" }))).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: pt("SwitchToPluginView") }));
    expect(onSwitchBack).toHaveBeenCalledTimes(1);
  });

  function createIntegrationRouter(initialPath: string, plugins: Schemas["http.PluginResp"][]) {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: plugins });
      if (path === "/api/v1/channels/{channelID}") {
        return ok({
          id: "ch_dc",
          type: "discord",
          name: "Discord",
          online: true,
          remote: false,
          uiManifest: {
            ui: {
              bridge: 1,
              sha256: CHANNEL_UI_SHA,
              document: "index.html",
            },
          },
        });
      }
      if (path === "/api/v1/channels") {
        return ok({
          items: [
            {
              id: "ch_dc",
              type: "discord",
              name: "Discord",
              online: true,
              remote: false,
              uiManifest: {
                ui: {
                  bridge: 1,
                  sha256: CHANNEL_UI_SHA,
                  document: "index.html",
                },
              },
            },
          ],
        });
      }
      if (path === "/api/v1/channels/{channelID}/tools") return ok({ items: [] });
      if (path === "/api/v1/channels/{channelID}/tasks") return ok({ items: [] });
      return ok({ items: [], pagination: {} });
    }) as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute({ component: () => <TooltipProvider><Outlet /></TooltipProvider> });
    const app = createRoute({ getParentRoute: () => root, id: "app", component: Outlet });
    const admin = createRoute({ getParentRoute: () => app, id: "admin", component: Outlet });
    void admin;
    const channelWs = createRoute({ getParentRoute: () => app, id: "channel-workspace", component: ChannelWorkspace });
    const channelDetail = createRoute({
      getParentRoute: () => channelWs,
      path: "/channels/$channelID",
      staticData: { channelSubnav: "view" as const },
      validateSearch: (s: Record<string, unknown>) => ({
        tab: typeof s.tab === "string" && s.tab ? s.tab : undefined,
        session: typeof s.session === "string" && s.session ? s.session : undefined,
        message: typeof s.message === "string" && s.message ? s.message : undefined,
        at: typeof s.at === "string" && s.at ? s.at : undefined,
        view: typeof s.view === "string" && s.view ? s.view : undefined,
        defaultView: s.defaultView === 1 || String(s.defaultView ?? "") === "1" ? "1" : undefined,
      }),
      component: ChannelDetailPage,
    });
    const pluginView = createRoute({
      getParentRoute: () => app,
      path: "/plugins/$pluginName/$pageID",
      validateSearch: (s: Record<string, unknown>) => ({
        reference: typeof s.reference === "string" && s.reference ? s.reference : undefined,
        channelID: typeof s.channelID === "string" && s.channelID ? s.channelID : undefined,
        session: typeof s.session === "string" && s.session ? s.session : undefined,
        message: typeof s.message === "string" && s.message ? s.message : undefined,
        at: typeof s.at === "string" && s.at ? s.at : undefined,
        view: typeof s.view === "string" && s.view ? s.view : undefined,
        action: typeof s.action === "string" && s.action ? s.action : undefined,
      }),
      component: PluginViewPage,
    });
    const router = createRouter({
      routeTree: root.addChildren([app.addChildren([channelWs.addChildren([channelDetail]), pluginView])]),
      history: createMemoryHistory({ initialEntries: [initialPath] }),
    });
    const rendered = render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    return { router, qc, ...rendered };
  }

  it("preserves ?defaultView=1 across custom Channel view ui.setRoute navigation", async () => {
    const plugins = [
      makePlugin("alpha-view", SHA_A, [{ id: "main", title: "Alpha Discord", replaces: "channel:discord" }]),
    ];
    const { container, router } = createIntegrationRouter("/channels/ch_dc", plugins);

    await waitFor(() => {
      expect(container.querySelector('[data-replaced-by="alpha-view"]')).toBeTruthy();
    });

    const helpBtn = screen.getByRole("button", { name: shellText("ShellHelp") });
    fireEvent.click(helpBtn);
    const switchBtn = await screen.findByRole("button", { name: pt("SwitchToDefaultView") });
    fireEvent.click(switchBtn);

    await waitFor(() => {
      expect(container.querySelector('[data-replaced-by="alpha-view"]')).toBeNull();
      expect(screen.getByText(formatMessage(pt("UsingDefaultView"), { name: "alpha-view" }))).toBeTruthy();
    });

    const iframe = await waitFor(() => {
      const el = container.querySelector("iframe") as HTMLIFrameElement | null;
      expect(el).toBeTruthy();
      expect(el!.src).toContain("/views/channel/ch_dc/");
      return el!;
    });

    const { port1, port2 } = makePortPair();
    const received: Array<{ id?: string; event?: string; value?: unknown; error?: string }> = [];
    port1.onmessage = (event) => received.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "ready" });
    });
    await waitFor(() => expect(received.some((m) => m.id === "r1" && m.value !== undefined)).toBe(true));

    act(() => {
      port1.postMessage({ id: "nav1", op: "ui.setRoute", route: { sessionID: "s2" } });
    });
    await waitFor(() => expect(received.some((m) => m.id === "nav1")).toBe(true));

    expect(router.state.location.pathname).toBe("/channels/ch_dc");
    expect((router.state.location.search as Record<string, unknown>).session).toBe("s2");
    expect(String((router.state.location.search as Record<string, unknown>).defaultView ?? "")).toBe("1");
    expect(container.querySelector('[data-replaced-by="alpha-view"]')).toBeNull();
    expect(screen.getByText(formatMessage(pt("UsingDefaultView"), { name: "alpha-view" }))).toBeTruthy();
  });

  it("keeps replaced /channels/$id page on host route with updated context on ui.setRoute", async () => {
    const plugins = [
      makePlugin("alpha-view", SHA_A, [{ id: "main", title: "Alpha Discord", replaces: "channel:discord" }]),
    ];
    const { container, router } = createIntegrationRouter("/channels/ch_dc", plugins);

    const iframe = await waitFor(() => {
      expect(container.querySelector('[data-replaced-by="alpha-view"]')).toBeTruthy();
      const el = container.querySelector("iframe") as HTMLIFrameElement | null;
      expect(el).toBeTruthy();
      return el!;
    });

    const { port1, port2 } = makePortPair();
    const received: Array<{ id?: string; event?: string; value?: unknown; error?: string }> = [];
    port1.onmessage = (event) => received.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "ready" });
    });
    await waitFor(() => expect(received.some((m) => m.id === "r1" && m.value !== undefined)).toBe(true));
    const readyCtx = (received.find((m) => m.id === "r1")!.value as { context: { contextRevision: number } }).context;
    const initialRev = readyCtx.contextRevision;

    act(() => {
      port1.postMessage({ id: "nav1", op: "ui.setRoute", route: { sessionID: "s2" } });
    });
    await waitFor(() => expect(received.some((m) => m.id === "nav1")).toBe(true));

    expect(router.state.location.pathname).toBe("/channels/ch_dc");
    expect((router.state.location.search as Record<string, unknown>).session).toBe("s2");
    expect(container.querySelector('[data-replaced-by="alpha-view"]')).toBeTruthy();

    await waitFor(() => {
      const ctxEvents = received.filter((m) => m.event === "context");
      expect(ctxEvents.length).toBeGreaterThan(0);
      const latest = ctxEvents[ctxEvents.length - 1].value as { sessionID?: string; contextRevision: number };
      expect(latest.sessionID).toBe("s2");
      expect(latest.contextRevision).toBeGreaterThan(initialRev);
    });
  });

  it("preserves channelID when a standalone plugin page calls ui.setRoute", async () => {
    const plugins = [
      makePlugin("alpha-view", SHA_A, [{ id: "main", title: "Alpha Page" }]),
    ];
    const { container, router } = createIntegrationRouter("/plugins/alpha-view/main?channelID=ch_1", plugins);

    const iframe = await waitFor(() => {
      const el = container.querySelector("iframe") as HTMLIFrameElement | null;
      expect(el).toBeTruthy();
      return el!;
    });

    const { port1, port2 } = makePortPair();
    const received: Array<{ id?: string; event?: string; value?: unknown; error?: string }> = [];
    port1.onmessage = (event) => received.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "ready" });
    });
    await waitFor(() => expect(received.some((m) => m.id === "r1" && m.value !== undefined)).toBe(true));
    const initialCtx = (received.find((m) => m.id === "r1")!.value as { context: { channelID?: string } }).context;
    expect(initialCtx.channelID).toBe("ch_1");

    act(() => {
      port1.postMessage({ id: "nav1", op: "ui.setRoute", route: { view: "detail" } });
    });
    await waitFor(() => expect(received.some((m) => m.id === "nav1")).toBe(true));

    expect(router.state.location.pathname).toBe("/plugins/alpha-view/main");
    expect((router.state.location.search as Record<string, unknown>).channelID).toBe("ch_1");
    expect((router.state.location.search as Record<string, unknown>).view).toBe("detail");
  });

  it("keeps replaced /entities and /library pages on their host routes on ui.setRoute", async () => {
    for (const host of [
      { target: "entities" as const, path: "/entities", pageID: "ent", title: "Alpha Entities", routeHost: { kind: "entities" as const } },
      { target: "library" as const, path: "/library", pageID: "ws", title: "Alpha Library", routeHost: { kind: "library" as const } },
    ]) {
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const candidate = {
        target: host.target,
        key: `alpha-view/${host.pageID}`,
        pluginName: "alpha-view",
        pageID: host.pageID,
        digest: SHA_A,
        title: host.title,
        ownPageIDs: [host.pageID],
        keepAlive: false,
      };
      const root = createRootRoute({ component: () => <TooltipProvider><Outlet /></TooltipProvider> });
      const hostRoute = createRoute({
        getParentRoute: () => root,
        path: host.path,
        component: () => (
          <ReplacedPageView
            candidate={candidate}
            fallbackTitle={host.title}
            routeHost={host.routeHost}
            onSwitchToDefaultView={vi.fn()}
          />
        ),
      });
      const pluginRoute = createRoute({
        getParentRoute: () => root,
        path: "/plugins/$pluginName/$pageID",
        component: () => <div data-testid="wrong-plugin-route" />,
      });
      const router = createRouter({
        routeTree: root.addChildren([hostRoute, pluginRoute]),
        history: createMemoryHistory({ initialEntries: [host.path] }),
      });

      const { container, unmount } = render(
        <QueryClientProvider client={qc}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      const iframe = await waitFor(() => {
        const el = container.querySelector("iframe") as HTMLIFrameElement | null;
        expect(el).toBeTruthy();
        return el!;
      });

      const { port1, port2 } = makePortPair();
      const received: Array<{ id?: string; value?: unknown; error?: string }> = [];
      port1.onmessage = (event) => received.push(event.data as never);

      act(() => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: iframe.contentWindow,
            ports: [port2 as unknown as MessagePort],
          }),
        );
        port1.postMessage({ id: "r1", op: "ready" });
      });
      await waitFor(() => expect(received.some((m) => m.id === "r1" && m.value !== undefined)).toBe(true));

      act(() => {
        port1.postMessage({ id: "nav1", op: "ui.setRoute", route: { view: "board" } });
      });
      await waitFor(() => expect(received.some((m) => m.id === "nav1")).toBe(true));

      expect(router.state.location.pathname).toBe(host.path);
      expect((router.state.location.search as Record<string, unknown>).view).toBe("board");
      expect(container.querySelector('[data-testid="wrong-plugin-route"]')).toBeNull();
      unmount();
    }
  });

  it("delivers context.actions, ui.invokeAction, and channel.aside draft.insert collaboration to replaced /channels/$id pages", async () => {
    const plugins: Schemas["http.PluginResp"][] = [
      makePlugin("alpha-view", SHA_A, [{ id: "main", title: "Alpha Discord", replaces: "channel:discord" }]),
      {
        name: "copilot",
        version: "1.0.0",
        description: "Copilot",
        enabled: true,
        builtin: false,
        documents: [],
        tools: [],
        capabilities: ["view"],
        acceptedMounts: {
          panels: [{ panelID: "assist", slot: "channel.aside", channelTypes: ["discord"] }],
          actions: [
            { actionID: "summarize-session", placement: "session.menu", channelTypes: ["discord"] },
            { actionID: "explain-msg", placement: "message.menu", channelTypes: ["discord"] },
          ],
        },
        ui: {
          digest: SHA_B,
          panels: [{ id: "assist", slot: "channel.aside", title: "Copilot", channelTypes: ["discord"] }],
          actions: [
            { id: "summarize-session", placement: "session.menu", title: "Summarize session", open: "assist", channelTypes: ["discord"] },
            { id: "explain-msg", placement: "message.menu", title: "Explain message", open: "assist", channelTypes: ["discord"] },
          ],
        },
      },
    ];

    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: plugins });
      if (path === "/api/v1/channels/{channelID}") {
        return ok({ id: "ch_dc", type: "discord", name: "Discord", online: true, remote: false });
      }
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true, remote: false }] });
      }
      if (path === "/api/v1/channels/{channelID}/tools") return ok({ items: [] });
      if (path === "/api/v1/channels/{channelID}/tasks") return ok({ items: [] });
      return ok({ items: [], pagination: {} });
    }) as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute({
      component: () => (
        <TooltipProvider>
          <PluginViewPoolProvider>
            <Outlet />
          </PluginViewPoolProvider>
        </TooltipProvider>
      ),
    });
    const app = createRoute({ getParentRoute: () => root, id: "app", component: Outlet });
    const channelWs = createRoute({ getParentRoute: () => app, id: "channel-workspace", component: ChannelWorkspace });
    const channelDetail = createRoute({
      getParentRoute: () => channelWs,
      path: "/channels/$channelID",
      staticData: { channelSubnav: "view" as const },
      validateSearch: (s: Record<string, unknown>) => ({
        session: typeof s.session === "string" && s.session ? s.session : undefined,
        defaultView: s.defaultView === 1 || String(s.defaultView ?? "") === "1" ? "1" : undefined,
      }),
      component: ChannelDetailPage,
    });
    const router = createRouter({
      routeTree: root.addChildren([app.addChildren([channelWs.addChildren([channelDetail])])]),
      history: createMemoryHistory({ initialEntries: ["/channels/ch_dc?session=ses_42"] }),
    });

    const { container } = render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const mainFrame = await waitFor(() => {
      expect(container.querySelector('[data-replaced-by="alpha-view"]')).toBeTruthy();
      const el = document.querySelector(`iframe[src="/api/v1/views/plugin/alpha-view/main/${SHA_A}?scheme=light"]`) as HTMLIFrameElement | null;
      expect(el).toBeTruthy();
      return el!;
    });

    let mainAcceptsDraft = true;
    const mainPair = makePortPair();
    const mainReceived: Array<{ id?: string; event?: string; value?: unknown; ackID?: string; error?: string; code?: string }> = [];
    mainPair.port1.onmessage = (event) => {
      const msg = event.data as { id?: string; event?: string; value?: unknown; ackID?: string; error?: string; code?: string };
      mainReceived.push(msg);
      if (msg?.event === "draft.insert" && typeof msg.ackID === "string") {
        mainPair.port1.postMessage({ type: "morning-plugin", id: msg.ackID, value: { inserted: mainAcceptsDraft } });
      }
    };
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: mainFrame.contentWindow,
          ports: [mainPair.port2 as unknown as MessagePort],
        }),
      );
      mainPair.port1.postMessage({ id: "mr1", op: "ready" });
    });

    await waitFor(() => expect(mainReceived.some((m) => m.id === "mr1" && m.value !== undefined)).toBe(true));
    const readyPayload = mainReceived.find((m) => m.id === "mr1")!.value as {
      capabilities: string[];
      context: { channelID: string; sessionID: string; contextRevision: number; actions: Array<{ id: string; placement: string }> };
    };
    expect(readyPayload.capabilities).toContain("ui.invokeAction");
    expect(readyPayload.context.actions.map((a) => a.id)).toEqual(["summarize-session", "explain-msg"]);

    act(() => {
      mainPair.port1.postMessage({
        id: "inv1",
        op: "ui.invokeAction",
        actionID: "explain-msg",
        payload: { sessionID: "ses_42", messageID: "msg_7", contextRevision: readyPayload.context.contextRevision },
      });
    });
    await waitFor(() => expect(mainReceived.some((m) => m.id === "inv1")).toBe(true));
    expect(mainReceived.find((m) => m.id === "inv1")?.error).toBeUndefined();

    const asideFrame = await waitFor(() => {
      const el = document.querySelector(`iframe[src="/api/v1/views/plugin/copilot/assist/${SHA_B}?scheme=light"]`) as HTMLIFrameElement | null;
      expect(el).toBeTruthy();
      return el!;
    });

    const asidePair = makePortPair();
    const asideReceived: Array<{ id?: string; event?: string; value?: unknown; error?: string; code?: string }> = [];
    asidePair.port1.onmessage = (event) => asideReceived.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: asideFrame.contentWindow,
          ports: [asidePair.port2 as unknown as MessagePort],
        }),
      );
      asidePair.port1.postMessage({ id: "ar1", op: "ready" });
    });

    await waitFor(() => {
      expect(asideReceived).toContainEqual({
        type: "morning-plugin",
        event: "ui.action",
        value: { kind: "action", id: "explain-msg", channelID: "ch_dc", sessionID: "ses_42", messageID: "msg_7" },
      });
    });

    const asideReady = asideReceived.find((m) => m.id === "ar1")!.value as { context: { contextRevision: number } };
    act(() => {
      asidePair.port1.postMessage({
        id: "draft-ok",
        op: "ui.insertDraft",
        text: "Draft for replaced page",
        options: { channelID: "ch_dc", sessionID: "ses_42", contextRevision: asideReady.context.contextRevision },
      });
    });
    await waitFor(() => expect(asideReceived.some((m) => m.id === "draft-ok")).toBe(true));
    expect(asideReceived.find((m) => m.id === "draft-ok")?.error).toBeUndefined();
    expect(mainReceived).toContainEqual(
      expect.objectContaining({
        type: "morning-plugin",
        event: "draft.insert",
        value: "Draft for replaced page",
        ackID: expect.any(String),
      }),
    );

    mainAcceptsDraft = false;
    act(() => {
      asidePair.port1.postMessage({
        id: "draft-denied",
        op: "ui.insertDraft",
        text: "No subscriber",
        options: { channelID: "ch_dc", sessionID: "ses_42", contextRevision: asideReady.context.contextRevision },
      });
    });
    await waitFor(() => expect(asideReceived.some((m) => m.id === "draft-denied")).toBe(true));
    expect(asideReceived.find((m) => m.id === "draft-denied")?.code).toBe("view_not_ready");
  });

  it("does not re-run useStatelessView on route navigation while still reading router.state.location on demand", async () => {
    let hookRenders = 0;
    const target: ViewTarget = { kind: "channel", channelID: "ch_dc", sha: SHA_A };
    const StableViewHost = memo(function StableViewHost() {
      hookRenders += 1;
      const { documentUrl, iframe } = useStatelessView(target);
      return documentUrl ? <iframe ref={iframe} title="stable-nav-frame" src={documentUrl} /> : null;
    });

    const rootRoute = createRootRoute({
      component: () => (
        <div>
          <StableViewHost />
          <Outlet />
        </div>
      ),
    });
    const routeA = createRoute({
      getParentRoute: () => rootRoute,
      path: "/entities",
      component: () => <div data-testid="route-a">A</div>,
    });
    const routeB = createRoute({
      getParentRoute: () => rootRoute,
      path: "/library",
      component: () => <div data-testid="route-b">B</div>,
    });
    const routeChannel = createRoute({
      getParentRoute: () => rootRoute,
      path: "/channels/$channelID",
      component: () => <div data-testid="route-channel">Channel</div>,
    });
    const router = createRouter({
      routeTree: rootRoute.addChildren([routeA, routeB, routeChannel]),
      history: createMemoryHistory({ initialEntries: ["/entities"] }),
    });
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const iframe = (await screen.findByTitle("stable-nav-frame")) as HTMLIFrameElement;
    await screen.findByTestId("route-a");
    const rendersAtRest = hookRenders;

    await act(async () => {
      await router.navigate({ to: "/library" });
    });
    await screen.findByTestId("route-b");
    expect(hookRenders).toBe(rendersAtRest);

    await act(async () => {
      await router.navigate({ to: "/entities", search: { defaultView: "1" } as never });
    });
    await screen.findByTestId("route-a");
    expect(hookRenders).toBe(rendersAtRest);

    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; error?: string }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "ready" });
      port1.postMessage({ id: "nav1", op: "ui.setRoute", route: { sessionID: "s9" } });
    });
    await waitFor(() => expect(replies.some((r) => r.id === "nav1")).toBe(true));
    expect(router.state.location.pathname).toBe("/channels/ch_dc");
    expect(String((router.state.location.search as Record<string, unknown>).defaultView ?? "")).toBe("1");
    expect((router.state.location.search as Record<string, unknown>).session).toBe("s9");
  });
});
