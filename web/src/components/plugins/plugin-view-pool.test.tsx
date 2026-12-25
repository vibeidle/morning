import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useRef, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client, type Channel, type Principal } from "@/lib/api";
import { events } from "@/lib/events";
import {
  collectPluginTheme,
  isIgnoredPluginConsoleError,
  DEFAULT_HANDSHAKE_TIMEOUT_MS,
  DEFAULT_IDLE_TIMEOUT_MS,
  MAX_POOLED_ASIDE_VIEWS,
  MAX_POOLED_MAIN_VIEWS,
  MAX_POOLED_PLUGIN_VIEWS,
  type ViewHeaderActionEvent,
  type ViewHeaderSpec,
  type ViewTarget,
} from "@/lib/plugin-session";
import { pluginListQuery, usePluginEvents } from "@/lib/plugins";
import {
  buildViewPoolKey,
  PluginViewPoolProvider,
  usePluginViewPool,
} from "@/components/plugins/plugin-view-pool";
import { SandboxedViewRuntime } from "@/components/plugins/sandboxed-view-runtime";
import { pt } from "@/locales/plugins";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
}));

const sessionState: { user?: Principal; isAdmin: boolean } = {
  user: {
    kind: "local_admin",
    admin: true,
    allChannels: true,
    allChannelsReadOnly: false,
    channelAccess: true,
    morningAccess: true,
    workspaceRead: false,
    channelPermissions: [],
  },
  isAdmin: true,
};

vi.mock("@/lib/auth", () => ({
  meKey: ["me"] as const,
  useSession: () => sessionState,
  canReadChannel: (user: Principal | undefined, channelID: string) =>
    !!user && (user.admin || user.allChannels || user.channelPermissions.some((grant) => grant.channelID === channelID)),
}));

const DIGESTS: Record<string, string> = {
  "view-a": "a".repeat(64),
  "view-b": "b".repeat(64),
  "view-c": "c".repeat(64),
  "view-d": "d".repeat(64),
  "view-e": "e".repeat(64),
  "aside-1": "f".repeat(64),
  "aside-2": "9".repeat(64),
  "aside-3": "8".repeat(64),
  "ch-v1": "1".repeat(64),
  "ch-v2": "2".repeat(64),
};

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

class FakeWebSocket {
  onopen: (() => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onclose: (() => void) | null = null;
  close() {}
}

afterEach(() => {
  cleanup();
  sessionState.user = {
    kind: "local_admin",
    admin: true,
    allChannels: true,
    allChannelsReadOnly: false,
    channelAccess: true,
    morningAccess: true,
    workspaceRead: false,
    channelPermissions: [],
  };
  sessionState.isAdmin = true;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function PoolDriver() {
  const pool = usePluginViewPool();
  const activate = (name: string, pinned: boolean, zone: "main" | "aside" = "main") => {
    const entryID = zone === "aside" ? "panel" : "main";
    const target: ViewTarget = { kind: "plugin", name, entryID, sha: DIGESTS[name] };
    pool?.activate({
      key: buildViewPoolKey(target),
      zone,
      target,
      iframeTitle: name,
      context: { slot: zone === "aside" ? "channel.aside" : "page" },
      handshakeTimeoutMs: DEFAULT_HANDSHAKE_TIMEOUT_MS,
      idleTimeoutMs: DEFAULT_IDLE_TIMEOUT_MS,
      pinned,
      rect: zone === "aside"
        ? { top: 0, left: 400, width: 320, height: 300 }
        : { top: 0, left: 0, width: 400, height: 300 },
    });
  };
  return (
    <div>
      {["view-a", "view-b", "view-c", "view-d", "view-e"].map((name) => (
        <div key={name}>
          <button type="button" onClick={() => activate(name, false, "main")}>
            {`open-${name}`}
          </button>
          <button type="button" onClick={() => activate(name, true, "main")}>
            {`pin-${name}`}
          </button>
        </div>
      ))}
      {["aside-1", "aside-2", "aside-3"].map((name) => (
        <div key={name}>
          <button type="button" onClick={() => activate(name, false, "aside")}>
            {`open-${name}`}
          </button>
          <button type="button" onClick={() => activate(name, true, "aside")}>
            {`pin-${name}`}
          </button>
        </div>
      ))}
    </div>
  );
}

function renderPool() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: [], pagination: {} } },
    response: new Response(null),
  } as never);
  vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: {} },
    response: new Response(null),
  } as never);
  vi.spyOn(client, "DELETE").mockResolvedValue({
    data: { code: "ok", data: {} },
    response: new Response(null),
  } as never);

  return render(
    <QueryClientProvider client={queryClient}>
      <PluginViewPoolProvider>
        <PoolDriver />
      </PluginViewPoolProvider>
    </QueryClientProvider>,
  );
}

function mountedFrameSrcs(): string[] {
  return Array.from(document.querySelectorAll("iframe"))
    .map((el) => el.getAttribute("src") ?? "")
    .sort();
}

function makeChannel(id: string, sha?: string): Channel {
  return {
    id,
    morningID: "mo_1",
    type: "discord",
    name: `Channel ${id}`,
    online: true,
    ...(sha
      ? {
          uiManifest: {
            ui: {
              bridge: 1,
              document: `media://file_${id}`,
              sha256: sha,
              title: `Custom ${id}`,
            },
          },
        }
      : {}),
  };
}

describe("pluginview theme sync, ResizeObserver filter, and pool keys", () => {
  it("collects exact app.css theme tokens and colorScheme in light and dark modes with zero legacy aliases", () => {
    document.documentElement.classList.remove("dark");
    const light = collectPluginTheme();
    expect(light.colorScheme).toBe("light");
    expect(light.background).toBeTruthy();
    expect(light.foreground).toBeTruthy();
    expect(light.card).toBeTruthy();
    expect(light.sidebar).toBeTruthy();
    expect(light.muted).toBeTruthy();
    expect(light["muted-foreground"]).toBeTruthy();
    expect(light.border).toBeTruthy();
    expect(light["border-subtle"]).toBeTruthy();
    expect(light.input).toBeTruthy();
    expect(light.primary).toBeTruthy();
    expect(light["primary-foreground"]).toBeTruthy();
    expect(light.accent).toBeTruthy();
    expect(light.destructive).toBeTruthy();
    expect(light["radius-control"]).toBeTruthy();
    expect(light["option-0-bg"]).toBeTruthy();
    expect(light["shadow-popover"]).toBeTruthy();
    for (const legacy of ["bg", "fg", "surface", "surface-subtle", "surface-muted", "fg-muted", "border-input", "accent-fg", "accent-text", "accentText", "danger"]) {
      expect(light[legacy]).toBeUndefined();
    }

    document.documentElement.classList.add("dark");
    const dark = collectPluginTheme();
    expect(dark.colorScheme).toBe("dark");
    expect(dark.background).not.toBe(light.background);
    document.documentElement.classList.remove("dark");
  });

  it("filters benign ResizeObserver loop notifications while preserving real errors", () => {
    expect(isIgnoredPluginConsoleError("ResizeObserver loop completed with undelivered notifications.")).toBe(true);
    expect(isIgnoredPluginConsoleError("ResizeObserver loop limit exceeded")).toBe(true);
    expect(isIgnoredPluginConsoleError("TypeError: Cannot read properties of undefined")).toBe(false);
  });

  it("uses 10s handshake timeout, 10m idle timeout, and per-zone hard caps of 3 main + 2 aside", () => {
    expect(DEFAULT_HANDSHAKE_TIMEOUT_MS).toBe(10_000);
    expect(DEFAULT_IDLE_TIMEOUT_MS).toBe(600_000);
    expect(MAX_POOLED_MAIN_VIEWS).toBe(3);
    expect(MAX_POOLED_ASIDE_VIEWS).toBe(2);
    expect(MAX_POOLED_PLUGIN_VIEWS).toBe(5);
  });

  it("builds distinct pool keys for plugins (with entryID and optional reference) and channels", () => {
    const pluginKey = buildViewPoolKey({ kind: "plugin", name: "demo", entryID: "main", sha: DIGESTS["view-a"] });
    const pluginRefKey = buildViewPoolKey({ kind: "plugin", name: "demo", entryID: "main", sha: DIGESTS["view-a"], reference: "morning://plugins/demo/pages/main/p1" });
    const channelKey = buildViewPoolKey({ kind: "channel", channelID: "ch_1", sha: DIGESTS["ch-v1"] });
    expect(pluginKey).toBe("plugin::demo::main::");
    expect(pluginRefKey).toBe("plugin::demo::main::morning://plugins/demo/pages/main/p1");
    expect(channelKey).toBe("channel::ch_1");
    expect(new Set([pluginKey, pluginRefKey, channelKey]).size).toBe(3);
  });
});

describe("PluginViewPoolProvider multi-zone pooling, hard residency cap, and clean display hiding", () => {
  it("keeps main and aside zones active simultaneously without overlap", async () => {
    renderPool();

    fireEvent.click(screen.getByRole("button", { name: "open-view-a" }));
    fireEvent.click(screen.getByRole("button", { name: "open-aside-1" }));
    await waitFor(() =>
      expect(mountedFrameSrcs()).toEqual([
        `/api/v1/views/plugin/aside-1/panel/${DIGESTS["aside-1"]}?scheme=light`,
        `/api/v1/views/plugin/view-a/main/${DIGESTS["view-a"]}?scheme=light`,
      ]),
    );

    const mainWrapper = document.querySelector("[data-plugin-pool-entry='plugin::view-a::main::']") as HTMLElement;
    const asideWrapper = document.querySelector("[data-plugin-pool-entry='plugin::aside-1::panel::']") as HTMLElement;
    expect(mainWrapper.getAttribute("data-plugin-active")).toBe("true");
    expect(asideWrapper.getAttribute("data-plugin-active")).toBe("true");
    expect(mainWrapper.style.left).toBe("0px");
    expect(asideWrapper.style.left).toBe("400px");

    fireEvent.click(screen.getByRole("button", { name: "open-view-b" }));
    await waitFor(() => expect(mountedFrameSrcs()).toContain(`/api/v1/views/plugin/view-b/main/${DIGESTS["view-b"]}?scheme=light`));
    expect(document.querySelector("[data-plugin-pool-entry='plugin::aside-1::panel::']")?.getAttribute("data-plugin-active")).toBe("true");
    expect(document.querySelector("[data-plugin-pool-entry='plugin::view-a::main::']")?.getAttribute("data-plugin-active")).toBe("false");

    fireEvent.click(screen.getByRole("button", { name: "open-aside-2" }));
    await waitFor(() => expect(mountedFrameSrcs()).toContain(`/api/v1/views/plugin/aside-2/panel/${DIGESTS["aside-2"]}?scheme=light`));
    expect(document.querySelector("[data-plugin-pool-entry='plugin::view-b::main::']")?.getAttribute("data-plugin-active")).toBe("true");
    expect(document.querySelector("[data-plugin-pool-entry='plugin::aside-1::panel::']")?.getAttribute("data-plugin-active")).toBe("false");
  });

  it("prefers evicting oldest inactive non-pinned entries first and hides backgrounded frames with display:none", async () => {
    renderPool();

    fireEvent.click(screen.getByRole("button", { name: "pin-view-a" }));
    await waitFor(() => expect(mountedFrameSrcs()).toContain(`/api/v1/views/plugin/view-a/main/${DIGESTS["view-a"]}?scheme=light`));

    fireEvent.click(screen.getByRole("button", { name: "open-view-b" }));
    await waitFor(() => expect(mountedFrameSrcs()).toContain(`/api/v1/views/plugin/view-b/main/${DIGESTS["view-b"]}?scheme=light`));

    const hiddenWrapper = document.querySelector("[data-plugin-active='false']") as HTMLElement | null;
    expect(hiddenWrapper).not.toBeNull();
    expect(hiddenWrapper?.style.display).toBe("none");
    expect(hiddenWrapper?.style.top).toBe("");
    expect(hiddenWrapper?.style.left).toBe("");

    fireEvent.click(screen.getByRole("button", { name: "open-view-c" }));
    fireEvent.click(screen.getByRole("button", { name: "open-view-d" }));
    fireEvent.click(screen.getByRole("button", { name: "open-view-e" }));
    await waitFor(() => expect(mountedFrameSrcs()).toContain(`/api/v1/views/plugin/view-e/main/${DIGESTS["view-e"]}?scheme=light`));

    expect(mountedFrameSrcs()).toEqual([
      `/api/v1/views/plugin/view-a/main/${DIGESTS["view-a"]}?scheme=light`,
      `/api/v1/views/plugin/view-d/main/${DIGESTS["view-d"]}?scheme=light`,
      `/api/v1/views/plugin/view-e/main/${DIGESTS["view-e"]}?scheme=light`,
    ]);
  });

  it("enforces independent per-zone hard caps (3 main + 2 aside) even when all entries are pinned", async () => {
    renderPool();

    for (const name of ["view-a", "view-b", "view-c", "view-d", "view-e"]) {
      fireEvent.click(screen.getByRole("button", { name: `pin-${name}` }));
      await waitFor(() => expect(mountedFrameSrcs()).toContain(`/api/v1/views/plugin/${name}/main/${DIGESTS[name]}?scheme=light`));
    }

    expect(mountedFrameSrcs()).toEqual([
      `/api/v1/views/plugin/view-c/main/${DIGESTS["view-c"]}?scheme=light`,
      `/api/v1/views/plugin/view-d/main/${DIGESTS["view-d"]}?scheme=light`,
      `/api/v1/views/plugin/view-e/main/${DIGESTS["view-e"]}?scheme=light`,
    ]);

    for (const name of ["aside-1", "aside-2", "aside-3"]) {
      fireEvent.click(screen.getByRole("button", { name: `pin-${name}` }));
      await waitFor(() => expect(mountedFrameSrcs()).toContain(`/api/v1/views/plugin/${name}/panel/${DIGESTS[name]}?scheme=light`));
    }

    expect(mountedFrameSrcs()).toEqual([
      `/api/v1/views/plugin/aside-2/panel/${DIGESTS["aside-2"]}?scheme=light`,
      `/api/v1/views/plugin/aside-3/panel/${DIGESTS["aside-3"]}?scheme=light`,
      `/api/v1/views/plugin/view-c/main/${DIGESTS["view-c"]}?scheme=light`,
      `/api/v1/views/plugin/view-d/main/${DIGESTS["view-d"]}?scheme=light`,
      `/api/v1/views/plugin/view-e/main/${DIGESTS["view-e"]}?scheme=light`,
    ]);
  });

  it("evicts a disabled plugin from the pool and shows ViewUnavailable on plugin.changed", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    let enabled = true;
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/channels") {
        return { data: { code: "ok", data: { items: [], pagination: {} } }, response: new Response(null) };
      }
      return {
        data: {
          code: "ok",
          data: {
            items: [
              {
                name: "view-a",
                description: "Demo",
                version: "1.0.0",
                enabled,
                builtin: false,
                documents: [],
                functions: [],
                ui: {
                  digest: enabled ? DIGESTS["view-a"] : "",
                  pages: [{ id: "main", title: "View A" }],
                },
              },
            ],
          },
        },
        response: new Response(null),
      };
    }) as never);

    function LivePluginViewHarness() {
      usePluginEvents(true);
      const catalog = useQuery(pluginListQuery(true));
      const pkg = catalog.data?.find((item) => item.name === "view-a");
      const digest = pkg?.enabled ? pkg.ui?.digest : undefined;
      const target: ViewTarget | null = digest ? { kind: "plugin", name: "view-a", entryID: "main", sha: digest } : null;
      const externalError = catalog.isSuccess && !digest ? pt("ViewUnavailable") : undefined;
      return (
        <SandboxedViewRuntime
          target={target}
          iframeTitle="View A"
          context={{ slot: "page" }}
          externalError={externalError}
        />
      );
    }

    render(
      <QueryClientProvider client={queryClient}>
        <PluginViewPoolProvider>
          <LivePluginViewHarness />
        </PluginViewPoolProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(mountedFrameSrcs()).toEqual([`/api/v1/views/plugin/view-a/main/${DIGESTS["view-a"]}?scheme=light`]));

    enabled = false;
    await act(async () => {
      events.publish({
        id: "evt_plugin_disable",
        source: "/plugins/view-a",
        type: "plugin.changed",
        data: { name: "view-a", enabled: false, digest: DIGESTS["view-a"] },
      });
    });

    await waitFor(() => {
      expect(mountedFrameSrcs()).toEqual([]);
      expect(screen.getByRole("alert").textContent).toContain(pt("ViewUnavailable"));
    });
  });

  it("B2: pools Channel views across route transitions, restores header/subnav/actions on frame 1, and blocks background callbacks", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/channels") {
        return {
          data: { code: "ok", data: { items: [makeChannel("ch_1", DIGESTS["ch-v1"])], pagination: {} } },
          response: new Response(null),
        };
      }
      return { data: { code: "ok", data: { items: [] } }, response: new Response(null) };
    }) as never);

    const onHeaderChange = vi.fn<(header: ViewHeaderSpec | null) => void>();
    const onSubnavOpenChange = vi.fn<(open: boolean) => void>();

    function ChannelRouteHarness() {
      const [route, setRoute] = useState<"channel" | "info">("channel");
      const [restoredHeader, setRestoredHeader] = useState<ViewHeaderSpec | null>(null);
      const actionRef = useRef<((event: ViewHeaderActionEvent) => void) | null>(null);
      return (
        <div>
          <button type="button" onClick={() => setRoute("info")}>go-info</button>
          <button type="button" onClick={() => setRoute("channel")}>go-channel</button>
          <button type="button" onClick={() => actionRef.current?.({ kind: "action", id: "find" })}>trigger-action</button>
          <span data-testid="header-title">{restoredHeader?.title ?? ""}</span>
          <span data-testid="header-subnav">{String(Boolean(restoredHeader?.subnav))}</span>
          {route === "channel" ? (
            <SandboxedViewRuntime
              target={{ kind: "channel", channelID: "ch_1", sha: DIGESTS["ch-v1"], documentRef: "media://file_ch_1" }}
              iframeTitle="Channel ch_1"
              hostLabel="Discord"
              context={{ slot: "page", channelID: "ch_1", canWrite: true, isAdmin: true }}
              onHeaderChange={(h) => {
                onHeaderChange(h);
                setRestoredHeader(h);
              }}
              onSubnavOpenChange={onSubnavOpenChange}
              actionRef={actionRef}
            />
          ) : (
            <div data-testid="info-page">Channel Info</div>
          )}
        </div>
      );
    }

    render(
      <QueryClientProvider client={queryClient}>
        <PluginViewPoolProvider>
          <ChannelRouteHarness />
        </PluginViewPoolProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(mountedFrameSrcs()).toEqual([`/api/v1/views/channel/ch_1/${DIGESTS["ch-v1"]}?scheme=light`]));
    const iframe = document.querySelector("iframe") as HTMLIFrameElement;

    const { port1, port2 } = makePortPair();
    const received: Array<{ id?: string; event?: string; value?: unknown }> = [];
    port1.onmessage = (event) => received.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });
    const send = async (payload: Record<string, unknown>) => {
      const id = String(payload.id);
      port1.postMessage(payload);
      await waitFor(() => expect(received.some((m) => m.id === id)).toBe(true));
    };

    await send({ id: "r1", op: "ready" });
    await send({ id: "h1", op: "ui.setHeader", header: { title: "Work Chat", subnav: true } });
    await waitFor(() => {
      expect(screen.getByTestId("header-title").textContent).toBe("Work Chat");
      expect(screen.getByTestId("header-subnav").textContent).toBe("true");
    });

    fireEvent.click(screen.getByRole("button", { name: "go-info" }));
    expect(screen.getByTestId("info-page")).toBeTruthy();
    expect(document.querySelector("iframe")).toBe(iframe);
    expect(document.querySelector("[data-plugin-pool-entry='channel::ch_1']")?.getAttribute("data-plugin-active")).toBe("false");

    onHeaderChange.mockClear();
    onSubnavOpenChange.mockClear();
    await send({ id: "bg-h", op: "ui.setHeader", header: { title: "Updated In Background", subnav: true } });
    await send({ id: "bg-sub", op: "ui.setSubnavOpen", open: false });
    expect(onHeaderChange).not.toHaveBeenCalled();
    expect(onSubnavOpenChange).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "go-channel" }));
    expect(document.querySelector("iframe")).toBe(iframe);
    expect(screen.getByTestId("header-title").textContent).toBe("Updated In Background");
    expect(screen.getByTestId("header-subnav").textContent).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: "trigger-action" }));
    expect(received).toContainEqual({
      type: "morning-plugin",
      event: "ui.action",
      value: { kind: "action", id: "find" },
    });
  });

  it("B2: auto-replaces active Channel view on sha256 change, evicts backgrounded Channel on sha256 change, and evicts deleted/manifest-removed Channels", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    let channelsList: Channel[] = [
      makeChannel("ch_active", DIGESTS["ch-v1"]),
      makeChannel("ch_bg", DIGESTS["ch-v1"]),
    ];
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/channels") {
        return { data: { code: "ok", data: { items: channelsList, pagination: {} } }, response: new Response(null) };
      }
      return { data: { code: "ok", data: { items: [] } }, response: new Response(null) };
    }) as never);

    function Harness() {
      const [activeID, setActiveID] = useState<"ch_active" | "ch_bg">("ch_bg");
      return (
        <div>
          <button type="button" onClick={() => setActiveID("ch_active")}>show-active</button>
          <button type="button" onClick={() => setActiveID("ch_bg")}>show-bg</button>
          <SandboxedViewRuntime
            target={{ kind: "channel", channelID: activeID, sha: DIGESTS["ch-v1"], documentRef: `media://file_${activeID}` }}
            iframeTitle={activeID}
            context={{ slot: "page", channelID: activeID }}
          />
        </div>
      );
    }

    render(
      <QueryClientProvider client={queryClient}>
        <PluginViewPoolProvider>
          <Harness />
        </PluginViewPoolProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(mountedFrameSrcs()).toEqual([`/api/v1/views/channel/ch_bg/${DIGESTS["ch-v1"]}?scheme=light`]));
    fireEvent.click(screen.getByRole("button", { name: "show-active" }));
    await waitFor(() =>
      expect(mountedFrameSrcs()).toEqual([
        `/api/v1/views/channel/ch_active/${DIGESTS["ch-v1"]}?scheme=light`,
        `/api/v1/views/channel/ch_bg/${DIGESTS["ch-v1"]}?scheme=light`,
      ]),
    );

    channelsList = [
      makeChannel("ch_active", DIGESTS["ch-v2"]),
      makeChannel("ch_bg", DIGESTS["ch-v2"]),
    ];
    await act(async () => {
      events.publish({ id: "evt_ch_update", source: "/channels/ch_active", type: "channel.updated", data: {} });
    });

    await waitFor(() => {
      expect(mountedFrameSrcs()).toEqual([`/api/v1/views/channel/ch_active/${DIGESTS["ch-v2"]}?scheme=light`]);
    });

    channelsList = [makeChannel("ch_active")];
    await act(async () => {
      events.publish({ id: "evt_ch_removed", source: "/channels/ch_active", type: "channel.updated", data: {} });
    });

    await waitFor(() => {
      expect(mountedFrameSrcs()).toEqual([]);
    });
  });

  it("B2 auth boundary: keeps Channel entries for non-admin users while evicting plugins, and clears all entries on logout or principal change", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/channels") {
        return {
          data: { code: "ok", data: { items: [makeChannel("ch_1", DIGESTS["ch-v1"])], pagination: {} } },
          response: new Response(null),
        };
      }
      return { data: { code: "ok", data: { items: [] } }, response: new Response(null) };
    }) as never);

    function AuthDriver() {
      const pool = usePluginViewPool();
      return (
        <div>
          <button
            type="button"
            onClick={() => {
              const target: ViewTarget = { kind: "plugin", name: "view-a", entryID: "main", sha: DIGESTS["view-a"] };
              pool?.activate({
                key: buildViewPoolKey(target),
                target,
                iframeTitle: "view-a",
                context: { slot: "page" },
                handshakeTimeoutMs: DEFAULT_HANDSHAKE_TIMEOUT_MS,
                idleTimeoutMs: DEFAULT_IDLE_TIMEOUT_MS,
                pinned: false,
                rect: { top: 0, left: 0, width: 400, height: 300 },
              });
            }}
          >
            open-plugin
          </button>
          <button
            type="button"
            onClick={() => {
              const target: ViewTarget = { kind: "channel", channelID: "ch_1", sha: DIGESTS["ch-v1"] };
              pool?.activate({
                key: buildViewPoolKey(target),
                target,
                iframeTitle: "ch_1",
                context: { slot: "page", channelID: "ch_1" },
                handshakeTimeoutMs: DEFAULT_HANDSHAKE_TIMEOUT_MS,
                idleTimeoutMs: DEFAULT_IDLE_TIMEOUT_MS,
                pinned: false,
                rect: { top: 0, left: 0, width: 400, height: 300 },
              });
            }}
          >
            open-channel
          </button>
        </div>
      );
    }

    const view = render(
      <QueryClientProvider client={queryClient}>
        <PluginViewPoolProvider>
          <AuthDriver />
        </PluginViewPoolProvider>
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "open-plugin" }));
    fireEvent.click(screen.getByRole("button", { name: "open-channel" }));
    await waitFor(() =>
      expect(mountedFrameSrcs()).toEqual([
        `/api/v1/views/channel/ch_1/${DIGESTS["ch-v1"]}?scheme=light`,
        `/api/v1/views/plugin/view-a/main/${DIGESTS["view-a"]}?scheme=light`,
      ]),
    );

    sessionState.user = {
      kind: "apikey",
      apiKeyID: "key_reader",
      admin: false,
      allChannels: false,
      allChannelsReadOnly: false,
      channelAccess: false,
      morningAccess: false,
      workspaceRead: false,
      channelPermissions: [{ channelID: "ch_1", readOnly: true }],
    };
    sessionState.isAdmin = false;
    view.rerender(
      <QueryClientProvider client={queryClient}>
        <PluginViewPoolProvider>
          <AuthDriver />
        </PluginViewPoolProvider>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(mountedFrameSrcs()).toEqual([]));

    fireEvent.click(screen.getByRole("button", { name: "open-channel" }));
    await waitFor(() => expect(mountedFrameSrcs()).toEqual([`/api/v1/views/channel/ch_1/${DIGESTS["ch-v1"]}?scheme=light`]));

    sessionState.user = undefined;
    sessionState.isAdmin = false;
    view.rerender(
      <QueryClientProvider client={queryClient}>
        <PluginViewPoolProvider>
          <AuthDriver />
        </PluginViewPoolProvider>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(mountedFrameSrcs()).toEqual([]));
  });

  it("applies updateRect and scroll/resize geometry changes via direct DOM writes with 0 root pool provider re-renders", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { items: [], pagination: {} } },
      response: new Response(null),
    } as never);

    let rootRenderCount = 0;
    let poolRef: ReturnType<typeof usePluginViewPool> = null;
    function RenderProbe() {
      rootRenderCount += 1;
      poolRef = usePluginViewPool();
      return null;
    }

    let currentRect = { top: 44, left: 200, width: 600, height: 480 };
    const getBoundingClientRectSpy = vi
      .spyOn(HTMLElement.prototype, "getBoundingClientRect")
      .mockImplementation(() => ({
        ...currentRect,
        right: currentRect.left + currentRect.width,
        bottom: currentRect.top + currentRect.height,
        x: currentRect.left,
        y: currentRect.top,
        toJSON: () => ({}),
      }));

    try {
      render(
        <QueryClientProvider client={queryClient}>
          <PluginViewPoolProvider>
            <RenderProbe />
            <SandboxedViewRuntime
              target={{ kind: "plugin", name: "view-a", entryID: "main", sha: DIGESTS["view-a"] }}
              iframeTitle="View A"
              context={{ slot: "page" }}
            />
          </PluginViewPoolProvider>
        </QueryClientProvider>,
      );

      await waitFor(() =>
        expect(mountedFrameSrcs()).toEqual([`/api/v1/views/plugin/view-a/main/${DIGESTS["view-a"]}?scheme=light`]),
      );
      const wrapper = document.querySelector("[data-plugin-pool-entry='plugin::view-a::main::']") as HTMLElement;
      expect(wrapper).not.toBeNull();
      expect(wrapper.style.top).toBe("44px");
      expect(wrapper.style.left).toBe("200px");
      expect(wrapper.style.width).toBe("600px");
      expect(wrapper.style.height).toBe("480px");

      const rendersBeforeGeometry = rootRenderCount;

      act(() => {
        currentRect = { top: 88, left: 240, width: 640, height: 500 };
        window.dispatchEvent(new Event("scroll"));
      });
      expect(wrapper.style.top).toBe("88px");
      expect(wrapper.style.left).toBe("240px");
      expect(wrapper.style.width).toBe("640px");
      expect(wrapper.style.height).toBe("500px");
      expect(rootRenderCount).toBe(rendersBeforeGeometry);

      act(() => {
        currentRect = { top: 60, left: 180, width: 820, height: 610 };
        window.dispatchEvent(new Event("resize"));
      });
      expect(wrapper.style.top).toBe("60px");
      expect(wrapper.style.left).toBe("180px");
      expect(wrapper.style.width).toBe("820px");
      expect(wrapper.style.height).toBe("610px");
      expect(rootRenderCount).toBe(rendersBeforeGeometry);

      act(() => {
        poolRef?.updateRect("plugin::view-a::main::", { top: 10, left: 20, width: 300, height: 200 });
      });
      expect(wrapper.style.top).toBe("10px");
      expect(wrapper.style.left).toBe("20px");
      expect(wrapper.style.width).toBe("300px");
      expect(wrapper.style.height).toBe("200px");
      expect(rootRenderCount).toBe(rendersBeforeGeometry);
    } finally {
      getBoundingClientRectSpy.mockRestore();
    }
  });
});
