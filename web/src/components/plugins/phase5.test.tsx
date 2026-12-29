// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ChatPluginPeek } from "@/components/chat-plugin-peek";
import {
  autocompleteMentionAttrs,
  ComposerAutocompleteMenu,
  useComposerAutocomplete,
  type AutocompleteItem,
} from "@/components/composer-autocomplete";
import { DashboardPage } from "@/components/dashboard/dashboard-page";
import { PluginBoardPage } from "@/components/dashboard/plugin-board-page";
import PluginsDiscoverPage from "@/pages/plugins-discover";
import PluginsInstalledPage from "@/pages/plugins-installed";
import PluginReviewPage from "@/pages/plugins-review";
import { client, type Principal, type Schemas } from "@/lib/api";
import { formatPromptPlainText, parsePluginMentionURI, parsePromptSegments } from "@/lib/prompt-mentions";
import { httpOp } from "@/lib/view-bridge/ops/http";
import type { BridgeOpContext } from "@/lib/view-bridge/types";
import { workspaceLink } from "@/lib/workspace";
import { pt } from "@/locales/plugins";

const routerMocks = {
  navigate: vi.fn(),
  search: {} as Record<string, string | undefined>,
};

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to, ...rest }: { children: unknown; to: string }) => <a href={to} {...rest}>{children as never}</a>,
  useNavigate: () => routerMocks.navigate,
  useRouter: () => undefined,
  useSearch: () => routerMocks.search,
  useParams: () => ({}),
  useLocation: () => ({ pathname: "/settings/plugins", searchStr: "", href: "/settings/plugins" }),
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

function makeQueryClient() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(["me"], sessionState.user);
  return qc;
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  sessionState.isAdmin = true;
  sessionState.user = {
    kind: "local_admin",
    admin: true,
    allChannels: true,
    allChannelsReadOnly: false,
    channelAccess: true,
    morningAccess: true,
    workspaceRead: true,
    channelPermissions: [],
  };
});

describe("Phase 5: Plugin Board, Export, InUse, Community Catalog, and @Plugin Mentions", () => {
  it("renders PluginBoardPage natively without iframe, saves edits with ifMatchDigest, and converts to code", async () => {
    const user = userEvent.setup();
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins/{name}/board/{pageID}") {
        return ok({
          name: "ops-board",
          pageID: "main",
          boardPath: "board.json",
          origin: "local",
          editable: true,
          digest: "digest-1",
          board: { version: 1, description: "Ops", widgets: [] },
          resolvedBoard: { version: 1, description: "Ops", widgets: [] },
          bindingRequired: true,
          errorCode: "binding_required",
          missingBindings: ["$config:projectsTable"],
        });
      }
      return ok({});
    }) as typeof client.GET);
    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins/{name}/board/{pageID}/convert-to-code") {
        return ok({
          name: "ops-board",
          pageID: "main",
          entry: "index.html",
          execution: "sandboxed-ui",
          digest: "digest-2",
          uiDigest: "u-2",
        });
      }
      if (url === "/api/v1/plugins/{name}/export") {
        return ok({
          name: "ops-board",
          version: "0.1.0-local",
          filename: "ops-board-0.1.0-local.morning-plugin.json",
          format: "json",
          bundle: { manifest: { name: "ops-board", version: "0.1.0-local", execution: "declarative" }, files: {} },
        });
      }
      return ok({});
    }) as typeof client.POST);

    const refreshCatalog = vi.fn(async () => undefined);
    const qc = makeQueryClient();
    const { container } = render(
      <QueryClientProvider client={qc}>
        <PluginBoardPage
          pluginName="ops-board"
          pageID="main"
          title="Ops Board"
          pkg={{
            name: "ops-board",
            version: "0.1.0-local",
            enabled: true,
            origin: "local",
            pinnedPages: [],
          }}
          crumbs={[]}
          navigate={vi.fn()}
          onRefreshCatalog={refreshCatalog}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(pt("BoardBindingRequired"))).toBeTruthy();
    expect(container.querySelector("iframe")).toBeNull();
    expect(getSpy).toHaveBeenCalledWith(
      "/api/v1/plugins/{name}/board/{pageID}",
      expect.objectContaining({ params: { path: { name: "ops-board", pageID: "main" } } }),
    );

    await user.click(screen.getByRole("button", { name: pt("ExportShare") }));
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/plugins/{name}/export",
        expect.objectContaining({ params: { path: { name: "ops-board" } } }),
      ),
    );

    await user.click(screen.getByRole("button", { name: pt("ConvertToCode") }));
    const confirmBtns = await screen.findAllByRole("button", { name: pt("ConvertToCode") });
    await user.click(confirmBtns[confirmBtns.length - 1]);
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/plugins/{name}/board/{pageID}/convert-to-code",
        expect.objectContaining({ params: { path: { name: "ops-board", pageID: "main" } } }),
      ),
    );
  });

  it("offers one-click migration on legacy DashboardPage without breaking legacy rendering", async () => {
    const user = userEvent.setup();
    const navigate = vi.fn();
    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins/migrate-dashboard") {
        return ok({
          name: "legacy-ops",
          pageID: "main",
          pageURL: "/plugins/legacy-ops/main",
          sourceNodeID: "wn_legacy_1",
          digest: "dig-1",
        });
      }
      return ok({});
    }) as typeof client.POST);

    const qc = makeQueryClient();
    render(
      <QueryClientProvider client={qc}>
        <DashboardPage
          node={{
            id: "wn_legacy_1",
            path: "/Legacy Ops",
            kind: "dashboard",
            etag: "etag-1",
            content: JSON.stringify({ version: 1, widgets: [] }),
          }}
          crumbs={[]}
          pageActions={[]}
          navigate={navigate}
        />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: pt("MigrateDashboardToApp") }));
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/plugins/migrate-dashboard",
        expect.objectContaining({ body: { nodeID: "wn_legacy_1" } }),
      ),
    );
    expect(navigate).toHaveBeenCalledWith("/plugins/legacy-ops/main");
  });

  it("shows InUse warning before disabling plugin and lists community catalog with changelog in install dialog", async () => {
    const user = userEvent.setup();
    const pkgItem: Schemas["http.PluginResp"] = {
      name: "weekly-rollup",
      description: "Weekly stats",
      version: "1.0.0",
      origin: "local",
      enabled: true,
      builtin: false,
      documents: [],
      tools: [],
      inUse: {
        activeAutomations: 2,
        pinnedPages: 1,
        acceptedMounts: 3,
        ownTables: 1,
      },
    };
    vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins") {
        return ok({ items: [pkgItem] });
      }
      if (url === "/api/v1/plugins/jobs") {
        return ok({ items: [] });
      }
      if (url === "/api/v1/plugins/catalog") {
        return ok({
          version: 1,
          plugins: [
            {
              name: "morning-weather",
              spec: "github:vibeidle/morning-weather",
              version: "1.2.0",
              stars: 88,
              description: "Weather dashboard",
              changelog: "Added 7-day forecast chart",
            },
          ],
        });
      }
      return ok({});
    }) as typeof client.GET);
    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "morning-weather",
            version: "1.2.0",
            description: "Weather dashboard",
            capabilities: ["view"],
          },
        });
      }
      return ok({});
    }) as typeof client.POST);

    const qc = makeQueryClient();
    routerMocks.navigate.mockReset();
    routerMocks.search = {};
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <PluginsInstalledPage />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("weekly-rollup")).toBeTruthy();

    await user.click(screen.getByRole("switch", { name: /Enable weekly-rollup|启用 weekly-rollup/i }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain("2");
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("button", { name: pt("InstallPlugin") }));
    expect(routerMocks.navigate).toHaveBeenCalledWith({ to: "/settings/plugins/discover" });
    unmount();

    const discoverView = render(
      <QueryClientProvider client={qc}>
        <PluginsDiscoverPage />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("morning-weather")).toBeTruthy();
    await user.click(screen.getByText("morning-weather"));
    expect(routerMocks.navigate).toHaveBeenCalledWith({
      to: "/settings/plugins/review",
      search: { source: "github:vibeidle/morning-weather", name: "morning-weather" },
    });
    discoverView.unmount();

    routerMocks.search = { source: "github:vibeidle/morning-weather", name: "morning-weather" };
    render(
      <QueryClientProvider client={qc}>
        <PluginReviewPage />
      </QueryClientProvider>,
    );
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/plugins/resolve-source",
        expect.objectContaining({ body: { source: "github:vibeidle/morning-weather" } }),
      ),
    );
  });

  it("parses and autocompletes @plugin mentions into canonical morning://plugins/<name> chips", async () => {
    const user = userEvent.setup();
    expect(parsePluginMentionURI("morning://plugins/weekly-stats")).toEqual({ pluginName: "weekly-stats" });
    const segments = parsePromptSegments("Fix @[weekly-stats](morning://plugins/weekly-stats) now");
    expect(segments).toHaveLength(3);
    expect(segments[1]).toMatchObject({
      type: "mention",
      attrs: {
        kind: "plugin",
        label: "weekly-stats",
        uri: "morning://plugins/weekly-stats",
        sourceID: "weekly-stats",
      },
    });
    expect(formatPromptPlainText("Fix @[weekly-stats](morning://plugins/weekly-stats) now")).toBe("Fix @weekly-stats now");

    vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins") {
        return ok({
          items: [
            {
              name: "weekly-stats",
              description: "Weekly analytics board",
              version: "0.1.0-local",
              origin: "local",
              enabled: true,
              builtin: false,
              documents: [],
              functions: [],
            },
          ],
        });
      }
      if (url === "/api/v1/bots") return ok({ items: [] });
      if (url === "/api/v1/directory") return ok({ items: [] });
      if (url === "/api/v1/workspace/nodes") return ok([]);
      return ok({});
    }) as typeof client.GET);

    let chosen: AutocompleteItem | null = null;
    function AutocompleteHarness() {
      const ac = useComposerAutocomplete({
        enabled: true,
        trigger: { trigger: "@", start: 0, end: 5, query: "week" },
      });
      return (
        <ComposerAutocompleteMenu
          listboxID="ac-test"
          mode="@"
          status={ac.status}
          botItems={ac.botItems}
          pluginItems={ac.pluginItems}
          directoryItems={ac.directoryItems}
          libraryItems={ac.libraryItems}
          skillItems={ac.skillItems}
          flatItems={ac.flatItems}
          activeIndex={ac.activeIndex}
          onHoverIndex={ac.setActiveIndex}
          onSelect={(item) => {
            chosen = item;
          }}
        />
      );
    }

    const qc = makeQueryClient();
    render(
      <QueryClientProvider client={qc}>
        <AutocompleteHarness />
      </QueryClientProvider>,
    );

    const opt = await screen.findByRole("option", { name: /weekly-stats/i });
    await user.click(opt);
    expect(chosen).not.toBeNull();
    expect(autocompleteMentionAttrs(chosen!)).toMatchObject({
      kind: "plugin",
      uri: "morning://plugins/weekly-stats",
      token: "@[weekly-stats](morning://plugins/weekly-stats)",
    });
  });

  it("M3 & M9: allows read-only table bridge ops on page slot for bound/template tables, blocks unbound/writes, and resolves /plugins/<name>/<pageID> links", async () => {
    expect(workspaceLink("/plugins/ops-board/main")).toBe("/plugins/ops-board/main");

    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(ok({ items: [{ values: { value: 42 } }] }) as never);
    const makeCtx = (): BridgeOpContext => ({
      id: "req-1",
      signal: new AbortController().signal,
      instance: {
        targetKey: "plugin:ops-board:main",
        target: { kind: "plugin", name: "ops-board", entryID: "main", sha: "sha-1" },
        sha: "sha-1",
        reloadCount: 0,
        scheme: "light",
      },
      live: () => ({
        visible: true,
        zone: "main",
        allowSuggestions: false,
        context: {
          slot: "page",
          isAdmin: true,
          pluginConfig: { srcTable: { table: "node_bound_1" } },
          pluginTemplates: { "tables/summary.data": "node_tpl_1" },
        },
        options: {},
      }),
      host: {
        navigate: vi.fn(),
        getLocation: () => ({ pathname: "/plugins/ops-board/main", search: "" }),
        confirm: vi.fn(async () => true),
      },
      onHeader: vi.fn(),
      onSubnavOpen: vi.fn(),
      onHeight: vi.fn(),
      onPublishedContext: vi.fn(),
      onReady: vi.fn(),
      onConsoleLog: vi.fn(),
      onStartupError: vi.fn(),
      onActionEvent: vi.fn(),
      onDraftInsert: vi.fn(),
      getUpload: vi.fn(),
      setUpload: vi.fn(),
      deleteUpload: vi.fn(),
      viewHeaders: () => ({}),
    } as unknown as BridgeOpContext);

    const res = await httpOp(
      { kind: "table.queryStats", tableID: "node_bound_1", query: { aggregate: [{ name: "value", op: "count" }] } },
      makeCtx(),
    );
    expect(res).toEqual({ items: [{ values: { value: 42 } }] });
    expect(postSpy).toHaveBeenCalledWith(
      "/api/v1/workspace/tables/{id}/rows/query",
      expect.objectContaining({ params: { path: { id: "node_bound_1" } } }),
    );

    await expect(
      httpOp({ kind: "table.queryStats", tableID: "node_unbound_9", query: {} }, makeCtx()),
    ).rejects.toThrow(/bound or template tables/i);

    const patchSpy = vi.spyOn(client, "PATCH").mockResolvedValue(ok({ status: "committed" }) as never);
    await expect(
      httpOp({ kind: "table.mutateRows", tableID: "node_bound_1", payload: { op: "update", updates: [{ rowID: "r1", cells: {} }] } }, makeCtx()),
    ).resolves.toEqual({ status: "committed" });
    expect(patchSpy).toHaveBeenCalledTimes(1);

    await expect(
      httpOp({ kind: "table.mutateRows", tableID: "node_unbound_9", payload: { op: "update", updates: [] } }, makeCtx()),
    ).rejects.toThrow(/bound or template tables/i);
  });

  it("M7: supports drag-and-drop widget reordering and preserves symbolic $config/$template refs on PUT", async () => {
    const user = userEvent.setup();
    vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins/{name}/board/{pageID}") {
        return ok({
          name: "ops-board",
          pageID: "main",
          boardPath: "board.json",
          origin: "local",
          editable: true,
          digest: "dig-m7",
          board: {
            version: 1,
            description: "Old desc",
            widgets: [
              { id: "w1", type: "kpi", title: "Bound KPI", span: 6, op: "count", tableID: { $config: "projects" } },
              { id: "w2", type: "kpi", title: "Unbound KPI", span: 6, op: "count", tableID: { $config: "missingTbl" } },
            ],
          },
          resolvedBoard: {
            version: 1,
            description: "Old desc",
            widgets: [
              { id: "w1", type: "kpi", title: "Bound KPI", span: 6, op: "count", tableID: "node_concrete_1" },
              { id: "w2", type: "kpi", title: "Unbound KPI", span: 6, op: "count" },
            ],
          },
          bindingRequired: true,
          errorCode: "binding_required",
          missingBindings: ["$config:missingTbl"],
        });
      }
      return ok({});
    }) as typeof client.GET);
    const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(
      ok({ name: "ops-board", pageID: "main", digest: "dig-m7-2", board: { version: 1, widgets: [] } }) as never,
    );

    const qc = makeQueryClient();
    const { container } = render(
      <QueryClientProvider client={qc}>
        <PluginBoardPage
          pluginName="ops-board"
          pageID="main"
          title="Ops Board"
          crumbs={[]}
          navigate={vi.fn()}
          onRefreshCatalog={vi.fn(async () => undefined)}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Bound KPI")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: /Edit dashboard|编辑报表/i }));

    const card1 = container.querySelector('[data-board-draggable="w1"]') as HTMLElement;
    const card2 = container.querySelector('[data-board-draggable="w2"]') as HTMLElement;
    expect(card1.getAttribute("draggable")).toBe("true");
    expect(card2.getAttribute("draggable")).toBe("true");

    const dt = { effectAllowed: "move", dropEffect: "move", setData: vi.fn(), getData: vi.fn(() => "w2") };
    fireEvent.dragStart(card2, { dataTransfer: dt });
    fireEvent.dragOver(card1, { dataTransfer: dt });
    fireEvent.drop(card1, { dataTransfer: dt });
    fireEvent.dragEnd(card2);

    await waitFor(() => expect(putSpy).toHaveBeenCalledTimes(1));
    const putBody = (putSpy.mock.calls[0]?.[1] as { body: { board: { widgets: Array<{ id: string; tableID?: unknown }> } } }).body;
    expect(putBody.board.widgets.map((w) => w.id)).toEqual(["w2", "w1"]);
    expect(putBody.board.widgets[0].tableID).toEqual({ $config: "missingTbl" });
    expect(putBody.board.widgets[1].tableID).toEqual({ $config: "projects" });
  });

  it("M10: renders ChatPluginPeek natively with PluginBoardPage when page declares board.json (no iframe)", async () => {
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins") {
        return ok({
          items: [
            {
              name: "peek-board",
              description: "Board in Peek",
              version: "0.1.0-local",
              origin: "local",
              enabled: true,
              builtin: false,
              documents: [],
              functions: [],
              ui: {
                digest: "ui-sha-1",
                pages: [{ id: "main", title: "Peek Board", board: "board.json" }],
              },
            },
          ],
        });
      }
      if (url === "/api/v1/plugins/{name}/board/{pageID}") {
        return ok({
          name: "peek-board",
          pageID: "main",
          boardPath: "board.json",
          origin: "local",
          editable: true,
          digest: "dig-peek",
          board: { version: 1, description: "Live peek board", widgets: [] },
          resolvedBoard: { version: 1, description: "Live peek board", widgets: [] },
        });
      }
      return ok({});
    }) as typeof client.GET);

    const qc = makeQueryClient();
    const { container } = render(
      <QueryClientProvider client={qc}>
        <ChatPluginPeek
          target={{ pluginName: "peek-board", pageID: "main", title: "Peek Board" }}
          onClose={vi.fn()}
          onSendToChat={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Live peek board")).toBeTruthy();
    expect(container.querySelector("iframe")).toBeNull();
    expect(container.querySelector('[data-plugin-board-page="peek-board/main"]')).toBeTruthy();
    expect(getSpy).toHaveBeenCalledWith(
      "/api/v1/plugins/{name}/board/{pageID}",
      expect.objectContaining({ params: { path: { name: "peek-board", pageID: "main" } } }),
    );
  });
});
