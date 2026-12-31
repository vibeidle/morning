// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("@/lib/auth", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/auth")>();
  return {
    ...actual,
    useOptionalAdmin: () => true,
  };
});
import { ChatMessageRail } from "@/components/chat-message-rail";
import { ChatPluginPeekContext } from "@/components/chat-plugin-peek";
import { useComposerAutocomplete } from "@/components/composer-autocomplete";
import { DashboardWidgetCard } from "@/components/dashboard/widget-card";
import Markdown from "@/components/markdown";
import PluginDetailPage from "@/pages/plugin-detail";
import PluginsInstalledPage from "@/pages/plugins-installed";
import PluginReviewPage from "@/pages/plugins-review";
import { client, type Message, type Schemas } from "@/lib/api";
import { originalCall } from "@/lib/chat-workspace-history";
import { events, type CloudEvent } from "@/lib/events";
import type { Row } from "@/lib/turn";
import { chooseLocale } from "@/locales/locale-state";
import { pt } from "@/locales/plugins";
import AssistantPage from "@/pages/assistant";

const ok = <T,>(data: T) => ({ data: { code: "ok", data }, response: new Response(null) });

function makeQC() {
  return new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
}

beforeEach(() => {
  chooseLocale("en");
  if (typeof ResizeObserver === "undefined") {
    vi.stubGlobal("ResizeObserver", class {
      observe() {}
      disconnect() {}
    });
  }
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Plugin Install UX & Chat Authoring E2E regressions", () => {
  it("renders origin badges, preview capabilities/conflict/dev/pin, C5 expectedDigest, and local uninstall", async () => {
    const devPkg: Schemas["http.PluginResp"] = {
      name: "sample-connector",
      digest: "d".repeat(64),
      description: "Sample connector",
      version: "0.5.0",
      riskLevel: "elevated",
      permissions: ["exec"],
      visibility: "admin",
      origin: "dev",
      devDirectory: "/Users/dev/sample-connector",
      enabled: true,
      builtin: false,
      documents: [],
      tools: [],
    };
    const localPkg: Schemas["http.PluginResp"] = {
      name: "my-local-app",
      digest: "e".repeat(64),
      description: "Local app",
      version: "0.1.0-local",
      riskLevel: "sandboxed",
      visibility: "admin",
      origin: "local",
      enabled: false,
      approvalRequired: true,
      builtin: false,
      documents: [],
      tools: [],
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [devPkg, localPkg] });
      if (path === "/api/v1/plugins/{name}") {
        return ok({ ...localPkg, automationGroups: [], standaloneRules: [], skills: [] });
      }
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "my-local-app", documents: [] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/in-use") {
        return ok({ acceptedMounts: 0, activeAutomations: 0, ownTables: 0, pinnedPages: 0 });
      }
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, disabled: true, plugins: [] });
      return ok({});
    }) as never);

    const postCalls: Array<{ path: string; params?: unknown; body?: unknown }> = [];
    const putCalls: Array<{ path: string; params?: unknown; body?: unknown }> = [];
    const deleteCalls: Array<{ path: string; params?: unknown }> = [];

    const previewDigest = "f".repeat(64);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { params?: unknown; body?: unknown }) => {
      postCalls.push({ path, params: opts?.params, body: opts?.body });
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "fresh-app",
            version: "1.2.0",
            digest: previewDigest,
            riskLevel: "elevated",
            permissions: ["exec"],
            visibility: "admin",
            description: "Fresh app",
            capabilities: ["exec", "view"],
            approvedCapabilities: {
              permissions: ["exec"],
              visibility: "admin",
              domains: ["api.example.com"],
              skills: ["helper-skill"],
              rules: [{ key: "daily-sync", trigger: "cron", actionKind: "tool" }],
              mounts: [
                { kind: "panel", id: "aside", slot: "channel.aside", channelTypes: ["slack", "telegram"] },
                { kind: "action", id: "quick-act", placement: "channel.header" },
              ],
              tools: [
                { name: "status", readOnly: true, agentVisible: true },
                { name: "mutate", readOnly: false, agentVisible: true },
              ],
            },
            execWarning: "This plugin can run arbitrary programs on this machine",
            pages: [{ id: "main", title: "Fresh Home" }],
            panels: [{ id: "aside", slot: "channel.aside", title: "Aside Panel", channelTypes: ["slack", "telegram"] }],
            actions: [{ id: "quick-act", placement: "channel.header", title: "Quick Action" }],
            findings: [{ severity: "warn", category: "network", file: "index.html", line: 3, message: "Calls external URL" }],
          },
        });
      }
      if (path === "/api/v1/plugins/install") {
        return ok({ name: "fresh-app" });
      }
      return ok({ name: "ok", enabled: true });
    }) as never);
    vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts?: { params?: unknown; body?: unknown }) => {
      putCalls.push({ path, params: opts?.params, body: opts?.body });
      return ok({ name: "fresh-app", pinnedPages: ["main"] });
    }) as never);
    vi.spyOn(client, "DELETE").mockImplementation((async (path: string, opts?: { params?: unknown }) => {
      deleteCalls.push({ path, params: opts?.params });
      return ok({ deleted: true, uninstalled: true });
    }) as never);

    const root = createRootRoute({ component: () => <Outlet /> });
    const installedRoute = createRoute({ getParentRoute: () => root, path: "/settings/plugins", component: PluginsInstalledPage });
    const reviewRoute = createRoute({
      getParentRoute: () => root,
      path: "/settings/plugins/review",
      validateSearch: (s: Record<string, unknown>): { source?: string; name?: string } => ({
        source: typeof s.source === "string" ? s.source : undefined,
        name: typeof s.name === "string" ? s.name : undefined,
      }),
      component: PluginReviewPage,
    });
    const detailRoute = createRoute({
      getParentRoute: () => root,
      path: "/settings/plugins/installed/$name",
      validateSearch: (s: Record<string, unknown>): { tab?: string; doc?: string } => ({
        tab: typeof s.tab === "string" ? s.tab : undefined,
        doc: typeof s.doc === "string" ? s.doc : undefined,
      }),
      component: PluginDetailPage,
    });
    const router = createRouter({
      routeTree: root.addChildren([installedRoute, reviewRoute, detailRoute]),
      history: createMemoryHistory({ initialEntries: ["/settings/plugins"] }),
    });

    render(
      <QueryClientProvider client={makeQC()}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("my-local-app")).toBeTruthy();
    const table = within(screen.getByRole("table"));
    expect(table.getByText(new RegExp(pt("OriginDev")))).toBeTruthy();
    expect(table.getByText(pt("OriginLocal"))).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: pt("StatusPendingApproval") }));
    const approveDialog = await screen.findByRole("dialog");
    fireEvent.click(within(approveDialog).getByRole("button", { name: pt("ApproveConfirm") }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/{name}/approve",
        params: { path: { name: "my-local-app" } },
        body: { enable: true, expectedDigest: localPkg.digest },
      }),
    );

    await router.navigate({ to: "/settings/plugins/installed/$name", params: { name: "my-local-app" }, search: {} });
    fireEvent.keyDown(await screen.findByRole("button", { name: pt("MoreActions") }), { key: "ArrowDown" });
    const uninstallItem = await screen.findByRole("menuitem", { name: pt("Uninstall") });
    fireEvent.click(uninstallItem);
    const uninstallDialog = await screen.findByRole("dialog");
    fireEvent.click(within(uninstallDialog).getByRole("button", { name: pt("Uninstall") }));
    await waitFor(() =>
      expect(deleteCalls).toContainEqual({
        path: "/api/v1/plugins/{name}",
        params: { path: { name: "my-local-app" } },
      }),
    );

    await router.navigate({ to: "/settings/plugins/review", search: { source: "/Users/dev/fresh-app" } });
    expect(await screen.findByText("api.example.com")).toBeTruthy();
    expect(screen.getByText(/Calls external URL/)).toBeTruthy();

    const pinCheckbox = screen.getByRole("checkbox", { name: pt("ReviewPinToMenu") });
    expect(pinCheckbox.getAttribute("data-state")).toBe("checked");

    const execCheckbox = screen.queryByRole("checkbox", { name: pt("ReviewAgreeExec") });
    if (execCheckbox) {
      expect((screen.getByRole("button", { name: pt("Install") }) as HTMLButtonElement).disabled).toBe(true);
      fireEvent.click(execCheckbox);
    }

    fireEvent.click(screen.getByRole("button", { name: pt("Install") }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/install",
        params: undefined,
        body: {
          source: "/Users/dev/fresh-app",
          approvedDigest: previewDigest,
        },
      }),
    );
    await waitFor(() =>
      expect(putCalls).toContainEqual({
        path: "/api/v1/plugins/{name}/pin",
        params: { path: { name: "fresh-app" } },
        body: { pinnedPages: ["main"] },
      }),
    );
  });

  it("M2 & M4: blocks conflicting local overwrite and approves with frozen expectedDigest across refetch", async () => {
    let currentDigest = "e".repeat(64);
    const makeLocalPkg = (digest: string): Schemas["http.PluginResp"] => ({
      name: "watch-app",
      digest,
      description: "Watched app",
      version: "0.1.0",
      riskLevel: "elevated",
      permissions: ["exec"],
      visibility: "admin",
      origin: "dev",
      devDirectory: "/Users/dev/watch-app",
      enabled: false,
      approvalRequired: true,
      builtin: false,
      capabilities: ["exec"],
      documents: [],
      tools: [],
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [makeLocalPkg(currentDigest)] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, disabled: true, plugins: [] });
      if (path === "/api/v1/plugin-settings") return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      return ok({});
    }) as never);

    const postCalls: Array<{ path: string; params?: unknown; body?: unknown }> = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { params?: unknown; body?: unknown }) => {
      postCalls.push({ path, params: opts?.params, body: opts?.body });
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "plain-file",
            version: "1.0.0",
            digest: "b".repeat(64),
            riskLevel: "sandboxed",
            visibility: "admin",
            description: "Plain file conflict",
            conflict: {
              kind: "registered",
              existingOrigin: "local",
              existingPath: "/Users/dev/.morning/plugins-empty/plain-file",
              existingError: "Path exists on disk and is not a directory or symbolic link",
              overwriteBlocked: true,
            },
          },
        });
      }
      return ok({ name: "watch-app", enabled: true });
    }) as never);

    const qc = makeQC();
    const root = createRootRoute({ component: () => <Outlet /> });
    const installedRoute = createRoute({ getParentRoute: () => root, path: "/settings/plugins", component: PluginsInstalledPage });
    const reviewRoute = createRoute({
      getParentRoute: () => root,
      path: "/settings/plugins/review",
      validateSearch: (s: Record<string, unknown>): { source?: string; name?: string } => ({
        source: typeof s.source === "string" ? s.source : undefined,
        name: typeof s.name === "string" ? s.name : undefined,
      }),
      component: PluginReviewPage,
    });
    const router = createRouter({
      routeTree: root.addChildren([installedRoute, reviewRoute]),
      history: createMemoryHistory({ initialEntries: ["/settings/plugins"] }),
    });
    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole("button", { name: pt("StatusPendingApproval") }));
    const primaryDialog = await screen.findByRole("dialog");

    currentDigest = "a".repeat(64);
    await act(async () => {
      await qc.refetchQueries({ queryKey: ["plugins", true] });
    });

    fireEvent.click(within(primaryDialog).getByRole("checkbox"));
    fireEvent.click(within(primaryDialog).getByRole("button", { name: pt("ApproveConfirm") }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/{name}/approve",
        params: { path: { name: "watch-app" } },
        body: { enable: true, expectedDigest: "e".repeat(64) },
      }),
    );

    await router.navigate({ to: "/settings/plugins/review", search: { source: "/Users/dev/plain-file" } });
    expect(await screen.findByText(pt("ReviewConflictLocalTitle"))).toBeTruthy();
    expect(screen.getByText(pt("ReviewConflictLocalBody"))).toBeTruthy();
    expect(screen.queryByRole("button", { name: pt("Install") })).toBeNull();
  });

  it("M5: real AssistantPage binds live Side Peek auto-open to (sessionID, pluginName, digest), handles both arrival orders, and resets on session switch", async () => {
    window.scrollTo = (() => {}) as typeof window.scrollTo;
    window.matchMedia = ((query: string) => ({
      matches: query.includes("reduce") || query.includes("960px"),
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    })) as typeof window.matchMedia;

    const D1 = "1".repeat(64);
    const D2 = "2".repeat(64);
    const D3 = "3".repeat(64);
    const D4 = "4".repeat(64);

    const makePluginMsg = (
      id: string,
      sessionID: string,
      tool: "plugin.create" | "plugin.edit",
      name: string,
      digest: string,
      title: string,
      pageID: string,
    ): Message => ({
      id,
      sessionID,
      content: `Done ${title}`,
      type: "text",
      isSelf: false,
      status: "succeeded",
      time: "2026-12-24T10:00:00Z",
      payload: {
        projectionVersion: 2,
        callCards: [
          {
            blockID: `blk_${id}`,
            name: tool,
            step: id,
            callID: `call_${id}`,
            status: "succeeded",
            output: JSON.stringify({
              name,
              package: name,
              digest,
              epoch: `ep_${id}`,
              title,
              pageID,
              pageURL: `/plugins/${name}/${pageID}`,
              origin: "local",
              changedFiles: 1,
            }),
          },
        ],
      },
    });

    const parsedCheck = originalCall(
      {
        name: "plugin.edit",
        step: "2",
        callID: "c-edit",
        output: JSON.stringify({
          name: "old-app",
          digest: D2,
          title: "LatestTitle",
          pageID: "main",
          pageURL: "/plugins/old-app/main",
          origin: "local",
          changedFiles: 2,
        }),
      },
      "succeeded",
    );
    expect(parsedCheck?.plugin?.digest).toBe(D2);

    const listeners = new Set<(event: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn);
      return () => {
        listeners.delete(fn);
      };
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});

    const stored: Record<string, Message[]> = {
      "sess-1": [makePluginMsg("m1", "sess-1", "plugin.create", "old-app", D1, "OriginalTitle", "old")],
      "sess-card-first": [makePluginMsg("m3", "sess-card-first", "plugin.edit", "card-first-app", D3, "CardFirstTitle", "main")],
      "sess-a": [],
      "sess-b": [],
    };
    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true });
      if (path === "/api/v1/chat/sessions/{sessionID}") {
        const sid = opts?.params?.path?.sessionID ?? "";
        return ok({ id: sid, name: sid, contactID: "", groupID: "", content: "", lastMessageTime: "" });
      }
      if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/plugins") return ok({ items: [] });
      if (path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/sessions")) return ok({ items: [], pagination: {} });
      if (path.endsWith("/submessages")) return ok({ items: [], pagination: {} });
      if (path.endsWith("/messages")) {
        const sid = opts?.params?.path?.sessionID ?? "";
        return ok({ items: stored[sid] ?? [], pagination: {} });
      }
      return ok({});
    }) as never);

    const qc = makeQC();
    qc.setQueryData(["me"], { kind: "apikey", admin: true });
    const history = createMemoryHistory({ initialEntries: ["/assistant/sess-1"] });
    const root = createRootRoute();
    const list = createRoute({ getParentRoute: () => root, path: "/assistant", component: AssistantPage });
    const session = createRoute({ getParentRoute: () => list, path: "$sessionID" });
    const router = createRouter({ routeTree: root.addChildren([list.addChildren([session])]), history });

    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("OriginalTitle")).toBeTruthy();
    expect(document.querySelector("[data-chat-plugin-peek]")).toBeNull();

    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/old-app",
          data: { name: "old-app", digest: D2, sourceSessionID: "sess-other" },
        } as CloudEvent);
      }
    });
    expect(document.querySelector("[data-chat-plugin-peek]")).toBeNull();

    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/old-app",
          data: { name: "old-app", digest: D2, sourceSessionID: "sess-1" },
        } as CloudEvent);
      }
    });
    expect(document.querySelector("[data-chat-plugin-peek]")).toBeNull();

    stored["sess-1"] = [
      ...stored["sess-1"]!,
      makePluginMsg("m2", "sess-1", "plugin.edit", "old-app", D2, "LatestTitle", "latest"),
    ];
    await act(async () => {
      await qc.invalidateQueries();
    });

    await waitFor(() => {
      const peek = document.querySelector("[data-chat-plugin-peek]");
      expect(peek).not.toBeNull();
      expect(peek?.textContent).toContain("LatestTitle");
      expect(peek?.textContent).not.toContain("OriginalTitle");
    });

    await act(async () => {
      await router.navigate({ to: "/assistant/$sessionID", params: { sessionID: "sess-card-first" } });
    });
    expect(await screen.findByText("CardFirstTitle")).toBeTruthy();
    expect(document.querySelector("[data-chat-plugin-peek]")).toBeNull();

    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/card-first-app",
          data: { name: "card-first-app", digest: D3, sourceSessionID: "sess-card-first" },
        } as CloudEvent);
      }
    });
    await waitFor(() => {
      const peek = document.querySelector("[data-chat-plugin-peek]");
      expect(peek).not.toBeNull();
      expect(peek?.textContent).toContain("CardFirstTitle");
    });

    await act(async () => {
      await router.navigate({ to: "/assistant/$sessionID", params: { sessionID: "sess-a" } });
    });
    expect(document.querySelector("[data-chat-plugin-peek]")).toBeNull();

    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/switched-app",
          data: { name: "switched-app", digest: D4, sourceSessionID: "sess-a" },
        } as CloudEvent);
      }
    });

    await act(async () => {
      await router.navigate({ to: "/assistant/$sessionID", params: { sessionID: "sess-b" } });
    });
    stored["sess-a"] = [makePluginMsg("m4", "sess-a", "plugin.edit", "switched-app", D4, "SwitchedTitle", "main")];
    await act(async () => {
      await router.navigate({ to: "/assistant/$sessionID", params: { sessionID: "sess-a" } });
    });
    expect(await screen.findByText("SwitchedTitle")).toBeTruthy();
    expect(document.querySelector("[data-chat-plugin-peek]")).toBeNull();

    const openSpy = vi.fn();
    render(
      <ChatPluginPeekContext.Provider value={{ available: true, openPluginPeek: openSpy }}>
        <Markdown text="Open [Live Board](/plugins/live-board/main) now" variant="prose" />
      </ChatPluginPeekContext.Provider>,
    );
    const link = screen.getByRole("link", { name: "Live Board" });
    fireEvent.click(link, { ctrlKey: true });
    expect(openSpy).not.toHaveBeenCalled();
    fireEvent.click(link);
    expect(openSpy).toHaveBeenCalledWith({ pluginName: "live-board", pageID: "main" });
  });

  it("F3: preserves open Side Peek pageID, allowDiscard, and createdEpoch when live plugin.edit fires for the same plugin", async () => {
    window.scrollTo = (() => {}) as typeof window.scrollTo;
    window.matchMedia = ((query: string) => ({
      matches: query.includes("reduce") || query.includes("960px"),
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    })) as typeof window.matchMedia;

    const D1 = "a".repeat(64);
    const D2 = "b".repeat(64);
    const D3 = "c".repeat(64);
    const D4 = "d".repeat(64);
    const EPOCH = "ep_f3_draft_1";

    let currentDigest = D1;
    let currentUIDigest = "ui-v1";
    const listeners = new Set<(event: CloudEvent) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      listeners.add(fn);
      return () => {
        listeners.delete(fn);
      };
    });
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});

    const makeDraftMsg = (
      id: string,
      tool: "plugin.create" | "plugin.edit",
      digest: string,
      content: string,
      pageID = "main",
    ): Message => ({
      id,
      sessionID: "sess-f3",
      content,
      type: "text",
      isSelf: false,
      status: "succeeded",
      time: "2026-12-24T10:00:00Z",
      payload: {
        projectionVersion: 2,
        callCards: [
          {
            blockID: `blk_${id}`,
            name: tool,
            step: id,
            callID: `call_${id}`,
            status: "succeeded",
            output: JSON.stringify({
              name: "draft-app",
              package: "draft-app",
              digest,
              epoch: EPOCH,
              title: "Draft Main",
              pageID,
              pageURL: `/plugins/draft-app/${pageID}`,
              origin: "local",
              changedFiles: 1,
            }),
          },
        ],
      },
    });

    const stored: Record<string, Message[]> = { "sess-f3": [] };
    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/me") return ok({ kind: "apikey", admin: true });
      if (path === "/api/v1/chat/sessions/{sessionID}") {
        const sid = opts?.params?.path?.sessionID ?? "";
        return ok({ id: sid, name: sid, contactID: "", groupID: "", content: "", lastMessageTime: "" });
      }
      if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            {
              name: "draft-app",
              version: "0.1.0-local",
              digest: currentDigest,
              epoch: EPOCH,
              origin: "local",
              enabled: true,
              builtin: false,
              documents: [],
              functions: [],
              ui: {
                digest: currentUIDigest,
                pages: [
                  { id: "main", title: "Draft Main" },
                  { id: "details", title: "Draft Details" },
                ],
              },
            },
          ],
        });
      }
      if (path === "/api/v1/views/plugin/{name}/config") return ok({ name: "draft-app", config: {}, needsConfig: false });
      if (path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/sessions")) return ok({ items: [], pagination: {} });
      if (path.endsWith("/submessages")) return ok({ items: [], pagination: {} });
      if (path.endsWith("/messages")) {
        const sid = opts?.params?.path?.sessionID ?? "";
        return ok({ items: stored[sid] ?? [], pagination: {} });
      }
      return ok({});
    }) as never);

    const qc = makeQC();
    qc.setQueryData(["me"], { kind: "apikey", admin: true });
    const history = createMemoryHistory({ initialEntries: ["/assistant/sess-f3"] });
    const root = createRootRoute();
    const list = createRoute({ getParentRoute: () => root, path: "/assistant", component: AssistantPage });
    const session = createRoute({ getParentRoute: () => list, path: "$sessionID" });
    const router = createRouter({ routeTree: root.addChildren([list.addChildren([session])]), history });

    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listeners.size).toBeGreaterThan(0));

    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/draft-app",
          data: { name: "draft-app", digest: D1, uiDigest: "ui-v1", sourceSessionID: "sess-f3" },
        } as CloudEvent);
      }
    });
    stored["sess-f3"] = [
      makeDraftMsg("m1", "plugin.create", D1, "Created draft. Open [Draft Details](/plugins/draft-app/details) to inspect."),
    ];
    await act(async () => {
      await qc.invalidateQueries();
    });

    await waitFor(() => {
      const peek = document.querySelector("[data-chat-plugin-peek='draft-app']") as HTMLElement | null;
      expect(peek).not.toBeNull();
      expect(within(peek!).getByRole("heading", { name: "Draft Main" })).toBeTruthy();
      expect(within(peek!).getByRole("button", { name: pt("DiscardDraft") })).toBeTruthy();
    });

    currentDigest = D2;
    currentUIDigest = "ui-v2";
    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/draft-app",
          data: { name: "draft-app", digest: D2, uiDigest: "ui-v2", sourceSessionID: "sess-f3" },
        } as CloudEvent);
      }
    });
    stored["sess-f3"] = [
      ...stored["sess-f3"]!,
      makeDraftMsg("m2", "plugin.edit", D2, "Edited main page."),
    ];
    await act(async () => {
      await qc.invalidateQueries();
    });

    await waitFor(() => {
      const peek = document.querySelector("[data-chat-plugin-peek='draft-app']") as HTMLElement | null;
      expect(peek).not.toBeNull();
      expect(within(peek!).getByRole("heading", { name: "Draft Main" })).toBeTruthy();
      expect(within(peek!).getByRole("button", { name: pt("DiscardDraft") })).toBeTruthy();
    });

    const detailsLink = screen.getByRole("link", { name: "Draft Details" });
    fireEvent.click(detailsLink);
    await waitFor(() => {
      const peek = document.querySelector("[data-chat-plugin-peek='draft-app']") as HTMLElement | null;
      expect(peek).not.toBeNull();
      expect(within(peek!).getByRole("heading", { name: "Draft Details" })).toBeTruthy();
      expect(within(peek!).getByRole("link", { name: pt("OpenView") }).getAttribute("href")).toBe("/plugins/draft-app/details");
      expect(within(peek!).getByRole("button", { name: pt("DiscardDraft") })).toBeTruthy();
    });

    currentDigest = D3;
    currentUIDigest = "ui-v3";
    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/draft-app",
          data: { name: "draft-app", digest: D3, uiDigest: "ui-v3", sourceSessionID: "sess-f3" },
        } as CloudEvent);
      }
    });
    stored["sess-f3"] = [
      ...stored["sess-f3"]!,
      makeDraftMsg("m3", "plugin.edit", D3, "Edited again while viewing details.", "main"),
    ];
    await act(async () => {
      await qc.invalidateQueries();
    });

    await waitFor(() => expect(screen.getByText("Edited again while viewing details.")).toBeTruthy());
    const peekAfterEdit = document.querySelector("[data-chat-plugin-peek='draft-app']") as HTMLElement;
    expect(within(peekAfterEdit).getByRole("heading", { name: "Draft Details" })).toBeTruthy();
    expect(within(peekAfterEdit).getByRole("link", { name: pt("OpenView") }).getAttribute("href")).toBe("/plugins/draft-app/details");
    expect(within(peekAfterEdit).getByRole("button", { name: pt("DiscardDraft") })).toBeTruthy();

    fireEvent.click(within(peekAfterEdit).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(document.querySelector("[data-chat-plugin-peek]")).toBeNull());

    currentDigest = D4;
    currentUIDigest = "ui-v4";
    act(() => {
      for (const fn of listeners) {
        fn({
          type: "plugin.changed",
          source: "/plugins/draft-app",
          data: { name: "draft-app", digest: D4, uiDigest: "ui-v4", sourceSessionID: "sess-f3" },
        } as CloudEvent);
      }
    });
    stored["sess-f3"] = [
      ...stored["sess-f3"]!,
      makeDraftMsg("m4", "plugin.edit", D4, "Edited after peek closed.", "main"),
    ];
    await act(async () => {
      await qc.invalidateQueries();
    });

    await waitFor(() => {
      const peekReopened = document.querySelector("[data-chat-plugin-peek='draft-app']") as HTMLElement | null;
      expect(peekReopened).not.toBeNull();
      expect(within(peekReopened!).getByRole("heading", { name: "Draft Main" })).toBeTruthy();
      expect(within(peekReopened!).queryByRole("button", { name: pt("DiscardDraft") })).toBeNull();
    });
  });

  it("M7: DashboardWidgetCard handles missing widget.title without throwing", () => {
    render(
      <QueryClientProvider client={makeQC()}>
        <DashboardWidgetCard
          widget={{ id: "w1", type: "kpi", span: 6 } as never}
          dashboardID="dash-1"
          isAdmin={true}
          editing={false}
          canMoveLeft={false}
          canMoveRight={false}
          onEdit={vi.fn()}
          onRemove={vi.fn()}
          onMoveLeft={vi.fn()}
          onMoveRight={vi.fn()}
          onNavigate={vi.fn()}
        />
      </QueryClientProvider>,
    );
    expect(screen.getByRole("heading", { name: "Dashboard" })).toBeTruthy();
  });

  it("P1: deduplicates /Plugins/<name> directory in @ autocomplete while keeping child tables, and merges duplicate triggerIDs in ChatMessageRail", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins" || path === "/api/v1/views/plugins") {
        return ok({
          items: [{ name: "alpha-app", description: "Alpha", version: "1.0.0", enabled: true, visibility: "workspace", builtin: false, documents: [], functions: [] }],
        });
      }
      if (path === "/api/v1/workspace/nodes") {
        return ok([
          { id: "nd_dir", name: "alpha-app", path: "/Plugins/alpha-app", kind: "directory" },
          { id: "nd_tbl", name: "items.data", path: "/Plugins/alpha-app/items.data", kind: "table" },
        ]);
      }
      if (path === "/api/v1/directory") return ok({ items: [] });
      if (path === "/api/v1/bots") return ok({ items: [] });
      return ok({});
    }) as never);

    const qc = makeQC();
    qc.setQueryData(["me"], { admin: true, kind: "local" });
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(
      () =>
        useComposerAutocomplete({
          enabled: true,
          trigger: { trigger: "@", start: 0, end: 6, query: "alpha" },
        }),
      { wrapper },
    );

    await waitFor(() => expect(result.current.pluginItems.length).toBe(1));
    await waitFor(() => expect(result.current.libraryItems.some((i) => i.kind === "library" && i.path === "/Plugins/alpha-app/items.data")).toBe(true));
    expect(result.current.libraryItems.some((i) => i.kind === "library" && i.path === "/Plugins/alpha-app")).toBe(false);

    const rows: Row[] = [
      { type: "user", id: "u1", message: { id: "u1", content: "First question", time: "2026-12-24T10:00:00Z" } as never },
      { type: "turn", id: "a1", message: { id: "a1", replyTo: "u1", content: "Waiting approval", time: "2026-12-24T10:00:01Z" } as never, turn: {} as never, steers: [] },
      { type: "turn", id: "a1b", message: { id: "a1b", replyTo: "u1", content: "Final approved answer", time: "2026-12-24T10:00:05Z" } as never, turn: {} as never, steers: [] },
      { type: "user", id: "u2", message: { id: "u2", content: "Second question", time: "2026-12-24T10:01:00Z" } as never },
      { type: "turn", id: "a2", message: { id: "a2", replyTo: "u2", content: "Second answer", time: "2026-12-24T10:01:01Z" } as never, turn: {} as never, steers: [] },
      { type: "user", id: "u3", message: { id: "u3", content: "Third question", time: "2026-12-24T10:02:00Z" } as never },
      { type: "turn", id: "a3", message: { id: "a3", replyTo: "u3", content: "Third answer", time: "2026-12-24T10:02:01Z" } as never, turn: {} as never, steers: [] },
    ];
    const containerRef = { current: document.createElement("div") };
    const scrollerRef = { current: document.createElement("div") };
    render(<ChatMessageRail rows={rows} containerRef={containerRef} scrollerRef={scrollerRef} onJump={vi.fn()} />);
    const nav = screen.getByRole("navigation");
    const buttons = within(nav).getAllByRole("button");
    expect(buttons).toHaveLength(3);
    fireEvent.mouseEnter(buttons[0]!);
    expect(await screen.findByText("Final approved answer")).toBeTruthy();
  });
});
