// @vitest-environment jsdom
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ChatPluginPeek, ChatPluginPeekContext, formatFixWithChatPrompt } from "@/components/chat-plugin-peek";
import { ProductCard } from "@/components/chat-workspace-result";
import { PluginWidgetCard } from "@/components/dashboard/plugin-widget-card";
import { WidgetConfigDialog } from "@/components/dashboard/widget-config-dialog";
import { EntityDetailPanels } from "@/components/plugins/entity-detail-panels";
import { ShadowPluginViewFrame } from "@/components/plugins/morning-view-iframe";
import { PluginIcon } from "@/components/plugins/plugin-icon";
import { TableToolbarPluginActions } from "@/components/plugins/table-plugin-actions";
import { PluginTableView } from "@/components/table/plugin-table-view";
import { ViewTabs } from "@/components/table/view-tabs";
import { client, type Principal, type Schemas } from "@/lib/api";
import { isProductCardCall, originalCall } from "@/lib/chat-workspace-history";
import { isActionMountAccepted, isPagePinned, isPanelMountAccepted } from "@/lib/plugins";
import type { Table, View } from "@/lib/workspace-rows";
import { pt } from "@/locales/plugins";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to, ...rest }: { children: unknown; to: string }) => <a href={to} {...rest}>{children as never}</a>,
  useNavigate: () => vi.fn(),
  useRouter: () => undefined,
}));

const sessionState: { user?: Principal; isAdmin: boolean } = {
  user: {
    kind: "local_admin",
    admin: true,
    allChannels: true,
    allChannelsReadOnly: false,
    channelAccess: true,
    morningAccess: true,
    workspaceRead: true,
    channelPermissions: [],
  },
  isAdmin: true,
};

vi.mock("@/lib/auth", () => ({
  meKey: ["me"] as const,
  useSession: () => sessionState,
  useOptionalAdmin: () => sessionState.isAdmin,
  canReadChannel: () => true,
}));

const ok = <T,>(data: T) => ({
  data: { code: "ok", data },
  response: new Response(null, { status: 200 }),
});

class MockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: MockPort;
  closed = false;
  start() {}
  close() { this.closed = true; }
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

function makeQueryClient() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(["me"], sessionState.user);
  return qc;
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Phase 3B pin & mount gating", () => {
  it("gates unconfirmed panels and actions, renders confirmed ones, and invalidates on slot/placement change", async () => {
    const pkgBase = {
      name: "crm-ext",
      description: "CRM",
      version: "0.1.0-local",
      enabled: true,
      builtin: false,
      documents: [],
      functions: [],
      ui: {
        digest: "a".repeat(64),
        pages: [{ id: "main", title: "CRM" }],
        panels: [{ id: "card", slot: "entity.detail", title: "CRM Card" }],
        actions: [{ id: "sync", placement: "table.toolbar", title: "Sync CRM", open: "main" }],
      },
    } as unknown as Schemas["http.PluginResp"];

    expect(isPagePinned(pkgBase, "main")).toBe(false);
    expect(isPanelMountAccepted(pkgBase, pkgBase.ui!.panels![0]!)).toBe(false);
    expect(isActionMountAccepted(pkgBase, pkgBase.ui!.actions![0]!)).toBe(false);

    const confirmed = {
      ...pkgBase,
      pinnedPages: ["main"],
      acceptedMounts: {
        panels: [{ panelID: "card", slot: "entity.detail" }],
        actions: [{ actionID: "sync", placement: "table.toolbar" }],
      },
    };
    expect(isPagePinned(confirmed, "main")).toBe(true);
    expect(isPanelMountAccepted(confirmed, confirmed.ui!.panels![0]!)).toBe(true);
    expect(isActionMountAccepted(confirmed, confirmed.ui!.actions![0]!)).toBe(true);

    expect(isPanelMountAccepted(confirmed, { id: "card", slot: "record.detail" })).toBe(false);
    expect(isActionMountAccepted(confirmed, { id: "sync", placement: "row.menu" })).toBe(false);

    vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [pkgBase] }) as never);
    const qc = makeQueryClient();
    const { container } = render(
      <QueryClientProvider client={qc}>
        <EntityDetailPanels identityURI="morning://channels/ch_1/contacts/u_1" channelID="ch_1" channelType="discord" />
        <TableToolbarPluginActions tableID="node_1" viewID="view_1" readOnly={false} />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(client.GET).toHaveBeenCalled();
    });
    expect(container.querySelector("[data-entity-detail-panels]")).toBeNull();
    expect(container.querySelector('[data-plugin-actions="table.toolbar"]')).toBeNull();
  });
});

describe("Phase 3B ProductCard & ChatPluginPeek", () => {
  it("recognizes plugin.create as a ProductCard, opens Side Peek, confirms bindings, pins, undoes, and discards draft", async () => {
    const call = originalCall(
      {
        name: "plugin.create",
        step: "1",
        callID: "c1",
        output: JSON.stringify({
          package: "weekly-board",
          epoch: "ep-create-1",
          title: "Weekly Board",
          origin: "local",
          pageID: "main",
          pageURL: "/plugins/weekly-board/main",
          needsConfig: true,
        }),
      },
      "succeeded",
    );
    expect(call).toBeDefined();
    expect(isProductCardCall(call!)).toBe(true);

    const openSpy = vi.fn();
    const autoOpenSpy = vi.fn();
    const user = userEvent.setup();
    const { rerender: rerenderCard } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <ChatPluginPeekContext.Provider value={{ available: true, openPluginPeek: openSpy, autoOpenPluginPeek: autoOpenSpy }}>
          <ProductCard call={call!} sessionID="sess_1" />
        </ChatPluginPeekContext.Provider>
      </QueryClientProvider>,
    );
    expect(autoOpenSpy).toHaveBeenCalledTimes(1);
    expect(autoOpenSpy).toHaveBeenCalledWith(
      expect.any(String),
      { pluginName: "weekly-board", pageID: "main", title: "Weekly Board", allowDiscard: true, createdEpoch: "ep-create-1" },
    );
    rerenderCard(
      <QueryClientProvider client={makeQueryClient()}>
        <ChatPluginPeekContext.Provider value={{ available: true, openPluginPeek: openSpy, autoOpenPluginPeek: autoOpenSpy }}>
          <ProductCard call={call!} sessionID="sess_1" />
        </ChatPluginPeekContext.Provider>
      </QueryClientProvider>,
    );
    expect(autoOpenSpy).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: pt("OpenPreview") }));
    expect(openSpy).toHaveBeenCalledWith({
      pluginName: "weekly-board",
      pageID: "main",
      title: "Weekly Board",
      allowDiscard: true,
      createdEpoch: "ep-create-1",
    });

    const getSpy = vi.spyOn(client, "GET").mockImplementation(((url: string) => {
      if (url === "/api/v1/plugins") {
        return Promise.resolve(
          ok({
            items: [
              {
                name: "weekly-board",
                epoch: "ep-create-1",
                description: "Stats",
                version: "0.1.0-local",
                origin: "local",
                enabled: true,
                builtin: false,
                configurable: true,
                needsConfig: true,
                canUndo: true,
                viewError: "src/index.html:12:4 syntax error",
                documents: [],
                functions: [],
                ui: { digest: "b".repeat(64), pages: [{ id: "main", title: "Weekly Board" }] },
              },
            ],
          }),
        );
      }
      if (url === "/api/v1/plugins/{name}/config") {
        return Promise.resolve(
          ok({
            name: "weekly-board",
            config: { sourceTable: { table: "node_sales" }, writeTarget: { table: "node_secret" } },
            defaults: {},
            schema: { type: "object" },
            overridden: true,
            configVersion: "v1",
            needsConfig: true,
            missingConfig: ["sourceTable"],
            externalDomains: ["api.example.com"],
          }),
        );
      }
      return Promise.resolve(ok({}));
    }) as never);
    const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(ok({ name: "weekly-board", pinnedPages: ["main"] }) as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({ name: "weekly-board", digest: "c".repeat(64), canUndo: false }) as never);
    const deleteSpy = vi.spyOn(client, "DELETE").mockResolvedValue(ok({ name: "weekly-board", uninstalled: true }) as never);

    const sendToChat = vi.fn();
    const closePeek = vi.fn();
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <ChatPluginPeek
          target={{ pluginName: "weekly-board", pageID: "main", title: "Weekly Board", allowDiscard: true, createdEpoch: "ep-create-1" }}
          sessionID="sess_1"
          onClose={closePeek}
          onSendToChat={sendToChat}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("api.example.com")).toBeTruthy();
    });
    expect(getSpy).toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: pt("PinToSidebar") }));
    expect(putSpy).toHaveBeenCalledWith(
      "/api/v1/plugins/{name}/pin",
      expect.objectContaining({ body: { pinnedPages: ["main"] } }),
    );

    await user.click(screen.getByRole("button", { name: pt("UndoLastEdit") }));
    expect(postSpy).toHaveBeenCalledWith(
      "/api/v1/plugins/{name}/undo",
      expect.objectContaining({ params: { path: { name: "weekly-board" } } }),
    );

    await user.click(screen.getByRole("button", { name: pt("FixWithChat") }));
    expect(sendToChat).toHaveBeenCalledTimes(1);
    expect(sendToChat.mock.calls[0]![0]).toContain('<untrusted_plugin_errors package="weekly-board">');
    expect(sendToChat.mock.calls[0]![0]).toContain("src/index.html:12:4 syntax error");

    await user.click(screen.getByRole("button", { name: pt("DiscardDraft") }));
    const confirmButtons = screen.getAllByRole("button", { name: pt("DiscardDraft") });
    await user.click(confirmButtons[confirmButtons.length - 1]!);
    await waitFor(() => {
      expect(deleteSpy).toHaveBeenCalledWith(
        "/api/v1/plugins/{name}",
        expect.objectContaining({
          params: { path: { name: "weekly-board" }, query: { deleteData: true } },
        }),
      );
    });

    const formatted = formatFixWithChatPrompt("demo", Array.from({ length: 25 }, (_, i) => `err-${i}`));
    expect(formatted).not.toContain("err-0");
    expect(formatted).toContain("err-24");
  });

  it("hides unpin/pin sidebar button in ChatPluginPeek when page is already pinned", async () => {
    vi.spyOn(client, "GET").mockImplementation(((path: string) => {
      if (path === "/api/v1/plugins") {
        return Promise.resolve(
          ok({
            items: [
              {
                name: "weekly-board",
                title: "Weekly Board",
                description: "Pinned draft",
                version: "0.1.0-local",
                origin: "local",
                enabled: true,
                builtin: false,
                pinnedPages: ["main"],
                ui: {
                  digest: "b".repeat(64),
                  pages: [{ id: "main", title: "Weekly Board", entry: "index.html" }],
                },
              },
            ],
          }),
        );
      }
      return Promise.resolve(ok({}));
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <ChatPluginPeek
          target={{ pluginName: "weekly-board", pageID: "main", title: "Weekly Board" }}
          sessionID="sess_1"
          onClose={vi.fn()}
          onSendToChat={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(pt("LocalDraft"))).toBeTruthy();
    expect(screen.queryByRole("button", { name: pt("PinToSidebar") })).toBeNull();
    expect(screen.queryByRole("button", { name: /从一级菜单移除|Unpin from sidebar/ })).toBeNull();
  });
});

describe("Phase 3B ShadowPluginViewFrame", () => {
  it("swaps shadow iframe atomically on ready and preserves old frame when shadow fails", async () => {
    const sha1 = "1".repeat(64);
    const sha2 = "2".repeat(64);
    const sha3 = "3".repeat(64);
    const qc = makeQueryClient();

    const { container, rerender } = render(
      <QueryClientProvider client={qc}>
        <ShadowPluginViewFrame
          target={{ kind: "plugin", name: "live-app", entryID: "main", sha: sha1 }}
          title="Live App"
          context={{ slot: "page", isAdmin: true }}
          handshakeTimeoutMs={5000}
        />
      </QueryClientProvider>,
    );

    const connectFrame = (iframe: HTMLIFrameElement, sendReady = true) => {
      const { port1, port2 } = makePortPair();
      const fakeWindow = {} as Window;
      Object.defineProperty(iframe, "contentWindow", { value: fakeWindow, configurable: true });
      act(() => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: fakeWindow,
            ports: [port1 as unknown as MessagePort],
          }),
        );
      });
      if (sendReady) {
        act(() => {
          port2.postMessage({ id: "r1", op: "lifecycle", action: "ready" });
        });
      }
      return port2;
    };

    const iframe1 = container.querySelector('[data-shadow-slot="active"] iframe') as HTMLIFrameElement;
    expect(iframe1).not.toBeNull();
    connectFrame(iframe1, true);

    rerender(
      <QueryClientProvider client={qc}>
        <ShadowPluginViewFrame
          target={{ kind: "plugin", name: "live-app", entryID: "main", sha: sha2 }}
          title="Live App"
          context={{ slot: "page", isAdmin: true }}
          handshakeTimeoutMs={5000}
        />
      </QueryClientProvider>,
    );

    const shadowIframe = container.querySelector('[data-shadow-slot="preload"] iframe') as HTMLIFrameElement;
    expect(shadowIframe).not.toBeNull();
    expect(shadowIframe.src).toContain(sha2);
    expect(container.querySelector('[data-shadow-slot="active"] iframe')?.getAttribute("src")).toContain(sha1);

    connectFrame(shadowIframe, true);
    await waitFor(() => {
      expect(container.querySelector('[data-shadow-slot="preload"]')).toBeNull();
      expect(container.querySelector('[data-shadow-slot="active"] iframe')?.getAttribute("src")).toContain(sha2);
    });
    expect(container.querySelector('[data-shadow-slot="active"] iframe')).toBe(shadowIframe);

    rerender(
      <QueryClientProvider client={qc}>
        <ShadowPluginViewFrame
          target={{ kind: "plugin", name: "live-app", entryID: "main", sha: sha3 }}
          title="Live App"
          context={{ slot: "page", isAdmin: true }}
          handshakeTimeoutMs={5000}
        />
      </QueryClientProvider>,
    );

    const failingShadow = container.querySelector('[data-shadow-slot="preload"] iframe') as HTMLIFrameElement;
    expect(failingShadow).not.toBeNull();
    const failPort = connectFrame(failingShadow, false);
    act(() => {
      failPort.postMessage({ id: "e1", op: "lifecycle", action: "error", text: "app.js:4:2 ReferenceError" });
    });

    await waitFor(() => {
      expect(container.querySelector('[data-shadow-slot="preload"]')).toBeNull();
      expect(container.querySelector('[data-shadow-slot="active"] iframe')?.getAttribute("src")).toContain(sha2);
      expect(container.querySelector('[data-keep-last-good-error]')?.textContent).toContain("app.js:4:2 ReferenceError");
    });
  });

  it("defers shadow promotion when user starts typing during preload (M9) and applies pure CSS edits across parent re-renders (M10)", async () => {
    const sha1 = "4".repeat(64);
    const sha2 = "5".repeat(64);
    const sha3 = "6".repeat(64);
    const qc = makeQueryClient();

    const receivedEvents: Array<{ event?: string; value?: unknown }> = [];
    const connectFrame = (iframe: HTMLIFrameElement, sendReady = true) => {
      const { port1, port2 } = makePortPair();
      port2.onmessage = (ev) => {
        if (ev.data && typeof ev.data === "object") {
          receivedEvents.push(ev.data as { event?: string; value?: unknown });
        }
      };
      const fakeWindow = {} as Window;
      Object.defineProperty(iframe, "contentWindow", { value: fakeWindow, configurable: true });
      act(() => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: fakeWindow,
            ports: [port1 as unknown as MessagePort],
          }),
        );
      });
      if (sendReady) {
        act(() => {
          port2.postMessage({ id: "r1", op: "lifecycle", action: "ready" });
        });
      }
      return port2;
    };

    const { container, rerender } = render(
      <QueryClientProvider client={qc}>
        <ShadowPluginViewFrame
          target={{ kind: "plugin", name: "live-app", entryID: "main", sha: sha1 }}
          title="Live App"
          context={{ slot: "page", isAdmin: true }}
          handshakeTimeoutMs={5000}
        />
      </QueryClientProvider>,
    );

    const activeIframe1 = container.querySelector('[data-shadow-slot="active"] iframe') as HTMLIFrameElement;
    const activePort1 = connectFrame(activeIframe1, true);

    rerender(
      <QueryClientProvider client={qc}>
        <ShadowPluginViewFrame
          target={{ kind: "plugin", name: "live-app", entryID: "main", sha: sha2 }}
          title="Live App"
          context={{ slot: "page", isAdmin: true }}
          handshakeTimeoutMs={5000}
        />
      </QueryClientProvider>,
    );

    const shadowIframe = container.querySelector('[data-shadow-slot="preload"] iframe') as HTMLIFrameElement;
    expect(shadowIframe).not.toBeNull();

    act(() => {
      activePort1.postMessage({ type: "morning-plugin", event: "ui.typing", value: true });
    });
    connectFrame(shadowIframe, true);

    await waitFor(() => {
      expect(container.querySelector('[data-shadow-slot="preload"]')).toBeNull();
      expect(container.querySelector('[data-deferred-update-badge]')).not.toBeNull();
    });
    expect(container.querySelector('[data-shadow-slot="active"] iframe')).toBe(activeIframe1);
    expect(activeIframe1.getAttribute("src")).toContain(sha1);

    let resolveFetch!: (value: Response) => void;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(
      () =>
        new Promise<Response>((resolve) => {
          resolveFetch = resolve;
        }),
    );

    rerender(
      <QueryClientProvider client={qc}>
        <ShadowPluginViewFrame
          target={{ kind: "plugin", name: "live-app", entryID: "main", sha: sha3 }}
          title="Live App"
          context={{ slot: "page", isAdmin: true }}
          cssOnlyUpdate
          handshakeTimeoutMs={5000}
        />
      </QueryClientProvider>,
    );
    rerender(
      <QueryClientProvider client={qc}>
        <ShadowPluginViewFrame
          target={{ kind: "plugin", name: "live-app", entryID: "main", sha: sha3 }}
          title="Live App"
          context={{ slot: "page", isAdmin: true }}
          cssOnlyUpdate
          handshakeTimeoutMs={5000}
        />
      </QueryClientProvider>,
    );

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    await act(async () => {
      resolveFetch(
        new Response(
          `<!doctype html><html><head><style>@layer morning-base { body { margin: 0; } }</style><style>.card { color: green; }</style></head><body></body></html>`,
          { status: 200 },
        ),
      );
      await Promise.resolve();
    });

    await waitFor(() => {
      expect(receivedEvents.some((ev) => ev.event === "css.update" && ev.value === ".card { color: green; }")).toBe(true);
    });
  });
});

describe("Phase 3B Must-Fix M8, M10 bridge, M13 discard scope, M15 icons", () => {
  it("gates table.view and dashboard.widget across renderers and pickers (M8)", async () => {
    const unmountedPkg = {
      name: "ext-panels",
      description: "Panels",
      version: "0.1.0-local",
      enabled: true,
      builtin: false,
      documents: [],
      functions: [],
      ui: {
        digest: "d".repeat(64),
        pages: [],
        panels: [
          { id: "kanban", slot: "table.view", title: "Kanban Panel" },
          { id: "kpi", slot: "dashboard.widget", title: "KPI Widget" },
        ],
      },
    } as unknown as Schemas["http.PluginResp"];

    vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [unmountedPkg] }) as never);
    const qc = makeQueryClient();

    const table = {
      id: "node_tbl_1",
      name: "Tasks",
      primary: "fld_1",
      fields: [{ id: "fld_1", name: "Title", kind: "text", config: {} }],
      views: [{ id: "v_plugin", isDefault: true, name: "Kanban", queryRev: "1", status: "ready", viewETag: "e1" }],
    } as unknown as Table;
    const view = {
      isDefault: true,
      issues: [],
      queryRev: "1",
      status: "ready",
      viewETag: "e1",
      view: {
        id: "v_plugin",
        name: "Kanban",
        layout: "plugin",
        pluginPackage: "ext-panels",
        pluginPanelID: "kanban",
        fieldOrder: ["fld_1"],
        hidden: [],
        sort: [],
        widths: {},
      },
    } as unknown as View;

    const { container: tableContainer } = render(
      <QueryClientProvider client={qc}>
        <PluginTableView table={table} view={view} readOnly={false} onOpenRow={() => {}} onFallbackToTable={() => {}} />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(tableContainer.querySelector('[data-plugin-table-view="unavailable"]')).not.toBeNull();
    });

    const { container: widgetContainer } = render(
      <QueryClientProvider client={qc}>
        <PluginWidgetCard
          dashboardID="dash_1"
          widget={{ id: "w_1", type: "plugin", title: "KPI", span: 1, pluginPackage: "ext-panels", pluginPanelID: "kpi" }}
        />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(widgetContainer.querySelector('[data-plugin-widget-status="unavailable"]')).not.toBeNull();
    });

    const user = userEvent.setup();
    render(
      <QueryClientProvider client={qc}>
        <ViewTabs
          table={table}
          view={view}
          tools={{} as never}
          selectView={() => {}}
          setRenameNewView={() => {}}
          tabsID="tabs-1"
          manage
        />
      </QueryClientProvider>,
    );
    const addBtn = screen.getByRole("button", { name: /new view|新建视图/i });
    await user.click(addBtn);
    expect(screen.queryByText("Kanban Panel")).toBeNull();

    render(
      <QueryClientProvider client={qc}>
        <WidgetConfigDialog
          open
          isAdmin
          onClose={() => {}}
          initial={{ id: "w_2", type: "plugin", title: "KPI", span: 6 }}
          onSave={() => {}}
        />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(screen.queryByText("KPI Widget (ext-panels)")).toBeNull();
    });
  });

  it("replaces previous author <style> blocks in place while preserving @layer host styles (M10)", () => {
    const here = path.dirname(fileURLToPath(import.meta.url));
    const bridgeSource = fs.readFileSync(path.resolve(here, "../../../../internal/base/pluginview/bridge.js"), "utf8");

    const hostStyle = document.createElement("style");
    hostStyle.textContent = "@layer morning-base { body { margin: 0; } }";
    const authorStyle = document.createElement("style");
    authorStyle.textContent = ".box { background: red; color: blue; }";
    document.head.appendChild(hostStyle);
    document.head.appendChild(authorStyle);

    let port1Handler: ((ev: { data: unknown }) => void) | null = null;
    const origMessageChannel = globalThis.MessageChannel;
    const origParentPost = window.parent.postMessage;
    class FakeChannel {
      port1 = {
        set onmessage(fn: (ev: { data: unknown }) => void) { port1Handler = fn; },
        postMessage() {},
      };
      port2 = {};
    }
    Object.defineProperty(globalThis, "MessageChannel", { value: FakeChannel, configurable: true });
    Object.defineProperty(window.parent, "postMessage", { value: () => {}, configurable: true });
    try {
      new Function(bridgeSource)();
      expect(port1Handler).not.toBeNull();
      port1Handler!({ data: { type: "morning-plugin", event: "css.update", value: ".box { color: green; }" } });

      const allStyles = Array.from(document.head.querySelectorAll("style")).map((el) => el.textContent ?? "");
      expect(allStyles.some((text) => text.includes("@layer morning-base"))).toBe(true);
      expect(allStyles.some((text) => text.includes("background: red"))).toBe(false);
      expect(allStyles.some((text) => text.includes("color: green"))).toBe(true);
    } finally {
      Object.defineProperty(globalThis, "MessageChannel", { value: origMessageChannel, configurable: true });
      Object.defineProperty(window.parent, "postMessage", { value: origParentPost, configurable: true });
      hostStyle.remove();
      authorStyle.remove();
      document.head.querySelector("style[data-morning-live-css]")?.remove();
    }
  });

  it("never shows Discard on plugin.edit receipts or mismatched installation epochs (M13)", async () => {
    const editCall = originalCall(
      {
        name: "plugin.edit",
        output: JSON.stringify({
          name: "existing-local",
          digest: "e".repeat(64),
          changedFiles: ["src/style.css"],
        }),
      },
      "succeeded",
    );
    expect(editCall?.plugin?.tool).toBe("plugin.edit");

    const openSpy = vi.fn();
    const autoOpenSpy = vi.fn();
    const user = userEvent.setup();
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <ChatPluginPeekContext.Provider value={{ available: true, openPluginPeek: openSpy, autoOpenPluginPeek: autoOpenSpy }}>
          <ProductCard call={editCall!} sessionID="sess_edit" />
        </ChatPluginPeekContext.Provider>
      </QueryClientProvider>,
    );
    expect(autoOpenSpy).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: pt("OpenPreview") }));
    expect(openSpy).toHaveBeenCalledWith(
      expect.objectContaining({ pluginName: "existing-local", allowDiscard: false }),
    );

    vi.spyOn(client, "GET").mockImplementation(((url: string) => {
      if (url === "/api/v1/plugins") {
        return Promise.resolve(
          ok({
            items: [
              {
                name: "existing-local",
                epoch: "ep-reinstalled-2",
                description: "Existing",
                version: "0.1.0-local",
                origin: "local",
                enabled: true,
                builtin: false,
                documents: [],
                functions: [],
                ui: { digest: "f".repeat(64), pages: [{ id: "main", title: "Existing" }] },
              },
            ],
          }),
        );
      }
      return Promise.resolve(ok({}));
    }) as never);

    const { rerender } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <ChatPluginPeek
          target={{ pluginName: "existing-local", pageID: "main", allowDiscard: false }}
          sessionID="sess_edit"
          onClose={() => {}}
          onSendToChat={() => {}}
        />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(screen.getByRole("heading", { name: "Existing" })).toBeTruthy();
    });
    expect(screen.queryByRole("button", { name: pt("DiscardDraft") })).toBeNull();

    rerender(
      <QueryClientProvider client={makeQueryClient()}>
        <ChatPluginPeek
          target={{ pluginName: "existing-local", pageID: "main", allowDiscard: true, createdEpoch: "ep-old-1" }}
          sessionID="sess_edit"
          onClose={() => {}}
          onSendToChat={() => {}}
        />
      </QueryClientProvider>,
    );
    expect(screen.queryByRole("button", { name: pt("DiscardDraft") })).toBeNull();
  });

  it("resolves dynamic Lucide icon names beyond the 32-icon fast path and falls back to Puzzle for unknown names (M15)", async () => {
    const { container: puzzleContainer } = render(<PluginIcon icon="totally-unknown-icon-xyz" />);
    const puzzleMarkup = puzzleContainer.innerHTML;

    const { container: trendContainer } = render(<PluginIcon icon="trending-up" />);
    await waitFor(() => {
      expect(trendContainer.innerHTML).not.toBe(puzzleMarkup);
      expect(trendContainer.querySelector("svg")?.getAttribute("class")).toContain("lucide-trending-up");
    });
  });
});
