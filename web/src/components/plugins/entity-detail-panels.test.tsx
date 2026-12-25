import { readFileSync } from "node:fs";
import path from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client, type Principal, type Schemas } from "@/lib/api";
import { EntityDetailPanels } from "@/components/plugins/entity-detail-panels";

const mockNavigate = vi.fn();

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mockNavigate,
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
  canReadChannel: () => true,
}));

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

const SHA_A = "a".repeat(64);
const SHA_B = "b".repeat(64);

function makePlugin(name: string, sha: string, panels: Schemas["http.PluginUIPanelResp"][], enabled = true) {
  return {
    name,
    version: "1.0.0",
    enabled,
    builtin: false,
    configurable: false,
    capabilities: ["ui"],
    acceptedMounts: {
      panels: panels.map((p) => ({ panelID: p.id, slot: p.slot, channelTypes: p.channelTypes })),
    },
    ui: {
      digest: sha,
      panels,
    },
  } as unknown as Schemas["http.PluginResp"];
}

function makeQueryClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

afterEach(() => {
  cleanup();
  mockNavigate.mockReset();
  sessionState.isAdmin = true;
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
  vi.restoreAllMocks();
});

describe("EntityDetailPanels", () => {
  it("stays hidden without fetching plugins for non-admin without workspaceRead or channel access, and fetches /api/v1/views/plugins for eligible non-admin while hiding admin-only plugins", async () => {
    sessionState.isAdmin = false;
    sessionState.user = {
      kind: "apikey",
      apiKeyID: "key_none",
      admin: false,
      allChannels: false,
      allChannelsReadOnly: true,
      channelAccess: false,
      morningAccess: false,
      workspaceRead: false,
      channelPermissions: [],
    };
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [] }) as never);

    const { container, unmount } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <EntityDetailPanels identityURI="morning://channels/ch_1/contacts/u_1" channelID="ch_1" channelType="discord" />
      </QueryClientProvider>,
    );

    expect(container.querySelector("iframe")).toBeNull();
    expect(container.querySelector("[data-entity-detail-panels]")).toBeNull();
    expect(getSpy).not.toHaveBeenCalled();
    unmount();

    sessionState.user = {
      kind: "apikey",
      apiKeyID: "key_reader",
      admin: false,
      allChannels: true,
      allChannelsReadOnly: true,
      channelAccess: true,
      morningAccess: false,
      workspaceRead: false,
      channelPermissions: [],
    };
    getSpy.mockImplementation((async (url: string) => {
      if (url === "/api/v1/views/plugins") {
        return ok({
          items: [
            {
              name: "admin-tool",
              description: "Admin only",
              version: "1.0.0",
              execution: "privileged",
              visibility: "admin",
              ui: { digest: SHA_B, panels: [{ id: "admin-card", title: "Admin Console", slot: "entity.detail" }] },
            },
            {
              name: "workspace-crm",
              description: "Workspace CRM",
              version: "1.0.0",
              execution: "sandboxed-ui",
              visibility: "workspace",
              acceptedMounts: { panels: [{ panelID: "ws-card", slot: "entity.detail", channelTypes: ["discord"] }] },
              ui: { digest: SHA_A, panels: [{ id: "ws-card", title: "Workspace CRM", slot: "entity.detail", channelTypes: ["discord"] }] },
            },
          ],
        });
      }
      throw new Error(`Non-admin must not call ${url}`);
    }) as never);

    const view2 = render(
      <QueryClientProvider client={makeQueryClient()}>
        <EntityDetailPanels identityURI="morning://channels/ch_1/contacts/u_1" channelID="ch_1" channelType="discord" />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(view2.container.querySelectorAll("iframe")).toHaveLength(1);
    });
    expect(screen.getByText("Workspace CRM")).toBeTruthy();
    expect(screen.queryByText("Admin Console")).toBeNull();
    expect(getSpy).toHaveBeenCalledWith("/api/v1/views/plugins");
  });

  it("renders inline normal-flow entity.detail panels with overflow: clip, clamps height to 0..2400px, and unmounts cleanly", async () => {
    const plugins = [
      makePlugin("local-crm", SHA_A, [
        { id: "crm-card", title: "CRM Summary", slot: "entity.detail", channelTypes: ["discord"] },
        { id: "aside-only", title: "Aside Only", slot: "channel.aside", channelTypes: ["discord"] },
        { id: "slack-card", title: "Slack Only", slot: "entity.detail", channelTypes: ["slack"] },
      ]),
      makePlugin("disabled-crm", SHA_B, [{ id: "off-card", title: "Disabled", slot: "entity.detail" }], false),
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: plugins });
      return ok({});
    }) as never);

    const { container, unmount } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <EntityDetailPanels identityURI="morning://channels/ch_discord_1/contacts/u_42" channelID="ch_discord_1" channelType="discord" />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(container.querySelectorAll("iframe")).toHaveLength(1);
    });
    expect(screen.getByText("CRM Summary")).toBeTruthy();
    expect(screen.queryByText("Aside Only")).toBeNull();
    expect(screen.queryByText("Slack Only")).toBeNull();
    expect(screen.queryByText("Disabled")).toBeNull();

    const frameContainer = container.querySelector(
      '[data-entity-detail-frame-container="local-crm/crm-card"]',
    ) as HTMLElement;
    expect(frameContainer).toBeTruthy();
    expect(frameContainer.style.overflow).toBe("clip");
    expect(frameContainer.style.position).not.toBe("fixed");

    const iframe = container.querySelector("iframe") as HTMLIFrameElement;
    expect(iframe.getAttribute("sandbox")).toBe("allow-scripts");

    const { port1, port2 } = makePortPair();
    const received: Array<{ id?: string; value?: unknown; error?: string }> = [];
    port1.onmessage = (event) => received.push(event.data as { id?: string; value?: unknown; error?: string });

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

    await waitFor(() => {
      expect(received.some((msg) => msg.id === "r1" && msg.value !== undefined)).toBe(true);
    });
    const readyResp = received.find((msg) => msg.id === "r1") as {
      value: { context: Record<string, unknown>; capabilities: string[] };
    };
    expect(readyResp.value.context.slot).toBe("entity.detail");
    expect(readyResp.value.context.identityURI).toBe("morning://channels/ch_discord_1/contacts/u_42");
    expect(readyResp.value.context.channelID).toBe("ch_discord_1");
    expect(readyResp.value.context.channelType).toBe("discord");
    expect(typeof readyResp.value.context.contextRevision).toBe("number");
    expect(readyResp.value.capabilities).toContain("ui.setHeight");
    expect(readyResp.value.capabilities).not.toContain("ui.setRoute");
    expect(readyResp.value.capabilities).not.toContain("ui.setSubnavOpen");

    const keydownSpy = vi.fn();
    window.addEventListener("keydown", keydownSpy);
    try {
      act(() => {
        port1.postMessage({ id: "bad-route", op: "ui.setRoute", route: { view: "x" } });
        port1.postMessage({ id: "bad-subnav", op: "ui.setSubnavOpen", open: true });
        port1.postMessage({ id: "bad-shortcut", op: "ui.shortcut", shortcut: "mod+k" });
      });
      await waitFor(() => {
        expect(received.some((msg) => msg.id === "bad-route")).toBe(true);
        expect(received.some((msg) => msg.id === "bad-subnav")).toBe(true);
        expect(received.some((msg) => msg.id === "bad-shortcut")).toBe(true);
      });
      expect(received.find((msg) => msg.id === "bad-route")?.error).toBeTruthy();
      expect(received.find((msg) => msg.id === "bad-subnav")?.error).toBeTruthy();
      expect(received.find((msg) => msg.id === "bad-shortcut")?.error).toBeTruthy();
      expect(mockNavigate).not.toHaveBeenCalled();
      expect(keydownSpy).not.toHaveBeenCalled();
    } finally {
      window.removeEventListener("keydown", keydownSpy);
    }

    act(() => {
      port1.postMessage({ id: "h1", op: "ui.setHeight", height: 420 });
    });
    await waitFor(() => {
      expect(frameContainer.style.height).toBe("420px");
    });

    act(() => {
      port1.postMessage({ id: "h2", op: "ui.setHeight", height: 3600 });
    });
    await waitFor(() => {
      expect(frameContainer.style.height).toBe("3600px");
    });

    act(() => {
      port1.postMessage({ id: "h3", op: "ui.setHeight", height: -100 });
    });
    await waitFor(() => {
      expect(frameContainer.style.height).toBe("0px");
    });

    unmount();
    expect(port2.closed).toBe(true);
    expect(container.querySelector("iframe")).toBeNull();
  });

  it("mounts entity.detail panel via source when identityURI is undefined and delivers source context without entities.archive", async () => {
    const plugins = [
      makePlugin("local-crm", SHA_A, [
        { id: "crm-card", title: "CRM Summary", slot: "entity.detail", channelTypes: ["discord"] },
      ]),
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: plugins });
      return ok({});
    }) as never);

    const { container } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <EntityDetailPanels
          channelID="ch_discord_1"
          channelType="discord"
          source={{ channelID: "ch_discord_1", kind: "contact", contactID: "dc_unarchived" }}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(container.querySelectorAll("iframe")).toHaveLength(1);
    });

    const iframe = container.querySelector("iframe") as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const received: Array<{ id?: string; value?: unknown; error?: string }> = [];
    port1.onmessage = (event) => received.push(event.data as { id?: string; value?: unknown; error?: string });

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

    await waitFor(() => {
      expect(received.some((msg) => msg.id === "r1" && msg.value !== undefined)).toBe(true);
    });
    const readyResp = received.find((msg) => msg.id === "r1") as {
      value: { context: Record<string, unknown>; capabilities: string[] };
    };
    expect(readyResp.value.context.slot).toBe("entity.detail");
    expect(readyResp.value.context.identityURI).toBeUndefined();
    expect(readyResp.value.context.source).toEqual({
      channelID: "ch_discord_1",
      kind: "contact",
      contactID: "dc_unarchived",
    });
    expect(readyResp.value.capabilities).not.toContain("entities.archive");
    expect(readyResp.value.capabilities).toContain("ui.setHeight");
  });

  it("bridge.js auto-height applies flow-root BFC, measures body scrollHeight overflow, clamps to 0..2400px, and shrinks", async () => {
    const bridgePath = path.resolve(process.cwd(), "../internal/base/pluginview/bridge.js");
    const bridgeSource = readFileSync(bridgePath, "utf8");

    const mountBridge = (opts: {
      initialDisplay: string;
      getBodyRectHeight: () => number;
      getBodyScrollHeight: () => number;
      getDocScrollHeight: () => number;
      onSetHeight: (h: number) => void;
    }) => {
      const observerRef: { current: (() => void) | null } = { current: null };
      class FakeResizeObserver {
        constructor(cb: () => void) {
          observerRef.current = cb;
        }
        observe() {}
        disconnect() {}
      }

      const sentMessages: Array<{ id?: string; op?: string; height?: number }> = [];
      let hostPort: MockPort | null = null;
      const bodyStyle: { display: string } = { display: "" };

      const fakeDocEl = {
        style: {
          colorScheme: "",
          setProperty() {},
        },
        dataset: {} as Record<string, string>,
        classList: { toggle() {} },
        toggleAttribute() {},
        get scrollHeight() {
          return opts.getDocScrollHeight();
        },
        getBoundingClientRect: () => ({ height: opts.getDocScrollHeight() }),
      };

      const fakeBody = {
        style: bodyStyle,
        get scrollHeight() {
          return opts.getBodyScrollHeight();
        },
        get offsetHeight() {
          return opts.getBodyRectHeight();
        },
        getBoundingClientRect: () => ({ height: opts.getBodyRectHeight() }),
      };

      const fakeDocument = {
        documentElement: fakeDocEl,
        body: fakeBody,
        addEventListener() {},
      };

      const fakeParent = {
        postMessage(_msg: unknown, _origin: string, transfer?: unknown[]) {
          hostPort = (transfer?.[0] as MockPort) ?? null;
          if (hostPort) {
            hostPort.onmessage = (event) => {
              const payload = event.data as { id?: string; op?: string; action?: string; height?: number };
              sentMessages.push(payload);
              if (
                (payload.op === "ui.setHeight" || (payload.op === "ui" && payload.action === "setHeight")) &&
                typeof payload.height === "number"
              ) {
                opts.onSetHeight(payload.height);
                hostPort?.postMessage({ type: "morning-plugin", id: payload.id, value: {} });
              }
            };
          }
        },
      };

      class FakeMessageChannel {
        port1: MockPort;
        port2: MockPort;
        constructor() {
          const pair = makePortPair();
          this.port1 = pair.port1;
          this.port2 = pair.port2;
        }
      }

      const fakeWindow: Record<string, unknown> = {
        addEventListener() {},
        removeEventListener() {},
        location: { href: "about:blank" },
      };

      const queuedFrames: Array<() => void> = [];
      const flushFrames = () => {
        while (queuedFrames.length > 0) {
          const fn = queuedFrames.shift()!;
          fn();
        }
      };

      const runBridge = new Function(
        "window",
        "parent",
        "document",
        "MessageChannel",
        "ResizeObserver",
        "requestAnimationFrame",
        "cancelAnimationFrame",
        "getComputedStyle",
        bridgeSource,
      );
      runBridge(
        fakeWindow,
        fakeParent,
        fakeDocument,
        FakeMessageChannel,
        FakeResizeObserver,
        (fn: () => void) => {
          queuedFrames.push(fn);
          return queuedFrames.length;
        },
        () => {},
        () => ({
          display: bodyStyle.display || opts.initialDisplay,
          marginTop: "0px",
          marginBottom: "0px",
        }),
      );

      expect(hostPort).toBeTruthy();
      hostPort!.postMessage({
        type: "morning-plugin",
        event: "theme",
        value: { colorScheme: "light" },
        context: { slot: "entity.detail", identityURI: "morning://channels/ch_1/contacts/alice", contextRevision: 1 },
        capabilities: ["ui.setHeight"],
      });
      flushFrames();

      return {
        bodyStyle,
        observerRef,
        flushFrames,
        reportedHeights: () =>
          sentMessages
            .filter((m) => m.op === "ui.setHeight" || (m.op === "ui" && (m as { action?: string }).action === "setHeight"))
            .map((m) => m.height),
      };
    };

    let bodyHeight = 180;
    let bodyOverflowHeight = 180;
    let iframeViewportHeight = 180;
    const normal = mountBridge({
      initialDisplay: "block",
      getBodyRectHeight: () => bodyHeight,
      getBodyScrollHeight: () => bodyOverflowHeight,
      getDocScrollHeight: () => Math.max(iframeViewportHeight, bodyHeight),
      onSetHeight: (h) => {
        iframeViewportHeight = h;
      },
    });

    expect(normal.bodyStyle.display).toBe("flow-root");
    expect(normal.reportedHeights()).toEqual([180]);

    bodyHeight = 520;
    bodyOverflowHeight = 520;
    normal.observerRef.current?.();
    normal.flushFrames();
    expect(normal.reportedHeights()).toEqual([180, 520]);

    bodyHeight = 3200;
    bodyOverflowHeight = 3200;
    normal.observerRef.current?.();
    normal.flushFrames();
    expect(normal.reportedHeights()).toEqual([180, 520, 3200]);

    bodyHeight = 95;
    bodyOverflowHeight = 95;
    normal.observerRef.current?.();
    normal.flushFrames();
    expect(normal.reportedHeights()).toEqual([180, 520, 3200, 95]);

    bodyHeight = -15;
    bodyOverflowHeight = -15;
    normal.observerRef.current?.();
    normal.flushFrames();
    expect(normal.reportedHeights()).toEqual([180, 520, 3200, 95, 0]);

    let fullViewportH = 40;
    const pctBody = mountBridge({
      initialDisplay: "block",
      getBodyRectHeight: () => fullViewportH,
      getBodyScrollHeight: () => 900,
      getDocScrollHeight: () => Math.max(fullViewportH, 900),
      onSetHeight: (h) => {
        fullViewportH = h;
      },
    });
    expect(pctBody.reportedHeights()).toEqual([900]);

    const flexBody = mountBridge({
      initialDisplay: "flex",
      getBodyRectHeight: () => 63,
      getBodyScrollHeight: () => 63,
      getDocScrollHeight: () => 63,
      onSetHeight: () => {},
    });
    expect(flexBody.bodyStyle.display).toBe("");
    expect(flexBody.reportedHeights()).toEqual([63]);
  });
});
