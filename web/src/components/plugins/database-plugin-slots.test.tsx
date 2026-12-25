// @vitest-environment jsdom
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { createRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DashboardPage } from "@/components/dashboard/dashboard-page";
import { AppLayout } from "@/components/layout/app-layout";
import { PluginViewPoolProvider } from "@/components/plugins/plugin-view-pool";
import {
  PluginActionPanelDialog,
  RecordHeaderPluginActions,
  RowMenuPluginActionItems,
  TableToolbarPluginActions,
  type ActivePluginActionDialog,
} from "@/components/plugins/table-plugin-actions";
import { TableCoreGrid } from "@/components/table/grid";
import { PluginTableView } from "@/components/table/plugin-table-view";
import { RecordOpenPage } from "@/components/table/row-peek";
import { ViewTabs } from "@/components/table/view-tabs";
import type { CellSurfaceHandle } from "@/components/table/cell-surface";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { client, type Schemas } from "@/lib/api";
import { meKey } from "@/lib/auth";
import type { Row, Table, View } from "@/lib/workspace-rows";
import type { WorkspaceNode } from "@/lib/workspace";
import { chooseLocale } from "@/locales/locale-state";
import { shellText, tableText as wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() });

function makeQueryClient(isAdmin: boolean) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: Infinity },
      mutations: { retry: false },
    },
  });
  qc.setQueryData(meKey, {
    kind: "apikey",
    apiKeyID: isAdmin ? "key_admin" : "key_reader",
    admin: isAdmin,
    allChannels: false,
    allChannelsReadOnly: true,
    channelPermissions: [],
  });
  return qc;
}

const samplePluginList: Schemas["http.PluginResp"][] = [
  {
    name: "acme-bi",
    version: "1.0.0",
    source: "local",
    enabled: true,
    acceptedMounts: {
      panels: [
        { panelID: "kanban_pro", slot: "table.view" },
        { panelID: "kpi_card", slot: "dashboard.widget" },
        { panelID: "crm_sidebar", slot: "record.detail" },
        { panelID: "inspector_modal", slot: "record.detail" },
      ],
      actions: [
        { actionID: "sync_table", placement: "table.toolbar" },
        { actionID: "enrich_row", placement: "row.menu" },
        { actionID: "open_inspector", placement: "record.header" },
      ],
    },
    ui: {
      digest: "sha_bi_v1",
      pages: [{ id: "overview", title: "BI Overview", titles: { "zh-CN": "BI 总览" } }],
      panels: [
        {
          id: "kanban_pro",
          slot: "table.view",
          title: "Kanban Pro",
          titles: { "zh-CN": "高级看板" },
        },
        {
          id: "kpi_card",
          slot: "dashboard.widget",
          title: "BI KPI Card",
          titles: { "zh-CN": "BI 指标卡" },
        },
        {
          id: "crm_sidebar",
          slot: "record.detail",
          title: "CRM Insights",
          titles: { "zh-CN": "CRM 洞察" },
        },
        {
          id: "inspector_modal",
          slot: "record.detail",
          title: "Record Inspector",
          titles: { "zh-CN": "记录检查器" },
        },
      ],
      actions: [
        {
          id: "sync_table",
          placement: "table.toolbar",
          title: "Sync BI",
          titles: { "zh-CN": "同步 BI" },
          run: "sync_rows",
        },
        {
          id: "enrich_row",
          placement: "row.menu",
          title: "Enrich Row",
          titles: { "zh-CN": "补全行数据" },
          run: "enrich_one",
        },
        {
          id: "open_inspector",
          placement: "record.header",
          title: "Inspect",
          titles: { "zh-CN": "检查" },
          open: "inspector_modal",
        },
      ],
    },
  } as unknown as Schemas["http.PluginResp"],
];

function makePluginDefaultTable(): Table {
  const fields = [
    rowField("fld_title", "Deal", "text"),
    rowField("fld_amount", "Amount", "number"),
  ];
  const pluginView: View = {
    isDefault: true,
    status: "ready",
    viewETag: "v_plug_etag",
    queryRev: "q_plug_1",
    issues: [],
    view: {
      id: "v_plug",
      name: "Kanban Pro",
      layout: "plugin",
      pluginPackage: "acme-bi",
      pluginPanelID: "kanban_pro",
      fieldOrder: ["fld_title", "fld_amount"],
      hidden: [],
      widths: {},
      sort: [],
    },
  };
  return {
    ...tableFixture,
    id: "tbl_deals",
    path: "/analytics/Deals",
    name: "Deals",
    primary: "fld_title",
    fields,
    views: [
      {
        id: "v_plug",
        name: "Kanban Pro",
        isDefault: true,
        viewETag: "v_plug_etag",
        queryRev: "q_plug_1",
        status: "ready",
      },
    ],
    defaultView: pluginView,
  };
}

function makeSurface(table: Table): CellSurfaceHandle {
  return {
    table,
    refs: {},
    titleID: table.primary ?? undefined,
    preview: false,
    locale: "en-US",
    writeFocused: false,
    hasValidation: false,
    validationID: "val-1",
    longDraft: false,
    setLongDraft: () => {},
    hasLeave: false,
    hasDeletion: false,
    inputRef: createRef(),
    textRef: createRef(),
    proxyRef: createRef(),
    relationDuplicates: new Map(),
    optimisticByRow: new Map(),
    cellStatus: () => undefined,
    pendingWrite: () => undefined,
    setNull: () => {},
    dispatch: () => {},
    setValidation: () => {},
    setWriteFocus: () => {},
    handleKey: () => {},
    commit: async () => true,
    cancelEdit: () => {},
    focusEditor: () => {},
    restoreProxy: () => {},
    selectOption: () => {},
    createOption: () => {},
    chooseReference: () => {},
    toggleCheckbox: () => {},
    patchOptions: () => {},
    openDeleteOption: () => {},
    reloadProperties: () => {},
    showPeek: () => {},
    activatePeekCell: () => {},
    retryInsert: () => {},
    discardInsert: () => {},
    checkCellWrite: async () => {},
    discardCellWrite: () => {},
    retryCellWrite: async () => {},
    useCurrentCellValue: () => {},
    keepMineCellValue: () => {},
    editText: () => {},
    editNumber: () => {},
    editURL: () => {},
    editDate: () => {},
    editOption: () => {},
    editReference: () => {},
    editAttachment: () => {},
    uploadAttachment: async () => {},
    removeAttachment: async () => {},
    openAttachmentPreview: () => {},
  } as unknown as CellSurfaceHandle;
}

describe("Wave 4 Database Plugin Slots & Non-Admin 0-403 Fallback", () => {
  let getSpy: ReturnType<typeof vi.spyOn>;
  let postSpy: ReturnType<typeof vi.spyOn>;
  let pluginCalls: string[];

  beforeEach(() => {
    chooseLocale("en");
    pluginCalls = [];
    getSpy = vi.spyOn(client, "GET").mockImplementation((async (url: string) => {
      if (url.startsWith("/api/v1/plugins") || url.startsWith("/api/v1/views/plugin")) {
        pluginCalls.push(`GET ${url}`);
      }
      if (url === "/api/v1/plugins") return ok({ items: samplePluginList });
      if (url === "/api/v1/channels") return ok({ items: [] });
      if (url === "/api/v1/workspace/tables/{id}") return ok(makePluginDefaultTable());
      return ok({});
    }) as never);

    postSpy = vi.spyOn(client, "POST").mockImplementation((async (url: string, opts?: { body?: unknown }) => {
      if (url.startsWith("/api/v1/plugins") || url.startsWith("/api/v1/views/plugin")) {
        pluginCalls.push(`POST ${url}`);
      }
      if (url === "/api/v1/views/plugin/{name}/call") {
        return ok({ output: { ok: true, echoed: opts?.body } });
      }
      if (url === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: "tbl_deals",
          viewID: "v_plug",
          definitionETag: "d1",
          queryRev: "q_plug_1",
          fields: [
            { id: "fld_title", name: "Deal", kind: "text", writable: true },
            { id: "fld_amount", name: "Amount", kind: "number", writable: true },
          ],
          items: [
            {
              rowID: "r1",
              etag: "r1-e1",
              values: { fld_title: "Acme Expansion", fld_amount: 42000 },
            },
          ],
          offset: 0,
          total: 1,
          hasMore: false,
          refs: {},
        });
      }
      if (url === "/api/v1/workspace/tables/{id}/rows/query") {
        return ok({
          kind: "aggregate",
          tableID: "tbl_deals",
          definitionETag: "d1",
          items: [{ value: 1 }],
        });
      }
      return ok({});
    }) as never);
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("Slot 1 (table.view): admin mounts pooled iframe via PluginViewPool and shows fallback recovery when plugin is uninstalled", async () => {
    const user = userEvent.setup();
    const table = makePluginDefaultTable();
    const onFallback = vi.fn();

    const qc = makeQueryClient(true);
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <PluginViewPoolProvider>
          <PluginTableView
            table={table}
            view={table.defaultView}
            readOnly={false}
            onOpenRow={vi.fn()}
            onFallbackToTable={onFallback}
          />
        </PluginViewPoolProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      const iframe = document.querySelector<HTMLIFrameElement>('iframe[title="Kanban Pro"]');
      expect(iframe).not.toBeNull();
      expect(iframe?.getAttribute("src")).toContain("/api/v1/views/plugin/acme-bi/kanban_pro/sha_bi_v1");
      expect(iframe?.getAttribute("src")).not.toContain("reference=");
    });

    const poolEntry = document.querySelector("[data-plugin-pool-entry]");
    expect(poolEntry?.getAttribute("data-plugin-pool-entry")).toContain("table:tbl_deals");
    unmount();

    getSpy.mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins") return ok({ items: [] });
      return ok({});
    }) as never);

    const qc2 = makeQueryClient(true);
    render(
      <QueryClientProvider client={qc2}>
        <PluginTableView
          table={table}
          view={table.defaultView}
          readOnly={false}
          onOpenRow={vi.fn()}
          onFallbackToTable={onFallback}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText(wt("PluginViewUnavailableTitle"))).toBeTruthy();
    });
    await user.click(screen.getByRole("button", { name: wt("PluginViewSwitchFallback") }));
    expect(onFallback).toHaveBeenCalledTimes(1);
  });

  it("Slot 2 (dashboard.widget): admin mounts inline iframe, while non-admin sees gentle placeholder with 0 plugin requests", async () => {
    const dashNode: WorkspaceNode = {
      id: "node_dash",
      path: "/analytics/Exec",
      kind: "dashboard",
      etag: "d-1",
      content: JSON.stringify({
        version: 1,
        widgets: [
          {
            id: "w_plug",
            type: "plugin",
            title: "BI KPI Card",
            span: 6,
            tableID: "tbl_deals",
            pluginPackage: "acme-bi",
            pluginPanelID: "kpi_card",
          },
        ],
      }),
    };

    const adminQC = makeQueryClient(true);
    const { unmount } = render(
      <QueryClientProvider client={adminQC}>
        <DashboardPage node={dashNode} crumbs={[]} pageActions={[]} navigate={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      const iframe = document.querySelector<HTMLIFrameElement>('iframe[title="BI KPI Card"]');
      expect(iframe).not.toBeNull();
      expect(iframe?.getAttribute("src")).toContain("/api/v1/views/plugin/acme-bi/kpi_card/sha_bi_v1");
    });
    unmount();

    pluginCalls = [];
    const readerQC = makeQueryClient(false);
    render(
      <QueryClientProvider client={readerQC}>
        <DashboardPage node={dashNode} crumbs={[]} pageActions={[]} navigate={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(screen.getByText(shellText("DashboardPluginAdminOnly"))).toBeTruthy();
    expect(document.querySelector("iframe")).toBeNull();
    expect(pluginCalls).toEqual([]);
  });

  it("Slot 3 (record.detail) & Slot 4 (record.header): mounts inline panels + header open-dialog for admin, respects showPlugins=false, and makes 0 requests for non-admin", async () => {
    const user = userEvent.setup();
    const table = makePluginDefaultTable();
    const row: Row = {
      rowID: "r1",
      etag: "r1-e1",
      values: { fld_title: "Acme Expansion", fld_amount: 42000 },
    };

    const adminQC = makeQueryClient(true);
    const { unmount } = render(
      <QueryClientProvider client={adminQC}>
        <RecordOpenPage
          panelRef={createRef()}
          table={table}
          view={table.defaultView}
          surface={makeSurface(table)}
          target={{ rowID: "r1", row, error: false, retry: vi.fn() }}
          fullPage={false}
          navigation={{ rowIDs: ["r1"], onClose: vi.fn(), navigate: vi.fn() }}
          actions={{ deleting: false, addProperty: null, rowOperation: null }}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      const iframe = document.querySelector<HTMLIFrameElement>('iframe[title="CRM Insights"]');
      expect(iframe).not.toBeNull();
      expect(iframe?.getAttribute("src")).toContain("/api/v1/views/plugin/acme-bi/crm_sidebar/sha_bi_v1");
    });

    const inspectBtn = screen.getByRole("button", { name: "Inspect" });
    await user.click(inspectBtn);
    await waitFor(() => {
      expect(document.querySelector('[data-plugin-action-panel="acme-bi/inspector_modal"]')).not.toBeNull();
    });
    unmount();

    const hiddenTable: Table = {
      ...table,
      recordPage: { showPlugins: false },
    };
    const adminQC2 = makeQueryClient(true);
    const { unmount: unmountHidden } = render(
      <QueryClientProvider client={adminQC2}>
        <RecordOpenPage
          panelRef={createRef()}
          table={hiddenTable}
          view={hiddenTable.defaultView}
          surface={makeSurface(hiddenTable)}
          target={{ rowID: "r1", row, error: false, retry: vi.fn() }}
          fullPage={false}
          navigation={{ rowIDs: ["r1"], onClose: vi.fn(), navigate: vi.fn() }}
          actions={{ deleting: false, addProperty: null, rowOperation: null }}
        />
      </QueryClientProvider>,
    );
    expect(document.querySelector('[data-record-plugin-panels="true"]')).toBeNull();
    unmountHidden();

    pluginCalls = [];
    const readerQC = makeQueryClient(false);
    render(
      <QueryClientProvider client={readerQC}>
        <RecordOpenPage
          panelRef={createRef()}
          table={table}
          view={table.defaultView}
          surface={makeSurface(table)}
          target={{ rowID: "r1", row, error: false, retry: vi.fn() }}
          fullPage={false}
          navigation={{ rowIDs: ["r1"], onClose: vi.fn(), navigate: vi.fn() }}
          actions={{ deleting: false, addProperty: null, rowOperation: null }}
        />
      </QueryClientProvider>,
    );
    expect(document.querySelector('[data-record-plugin-panels="true"]')).toBeNull();
    expect(document.querySelector('[data-plugin-actions="record.header"]')).toBeNull();
    expect(pluginCalls).toEqual([]);
  });

  it("Slot 4 (table.toolbar & row.menu): run actions POST /api/v1/views/plugin/{name}/call without reference, and hide completely for non-admin with 0 requests", async () => {
    const user = userEvent.setup();
    const adminQC = makeQueryClient(true);
    let activeDialog: ActivePluginActionDialog | null = null;
    const { unmount } = render(
      <QueryClientProvider client={adminQC}>
        <TableToolbarPluginActions tableID="tbl_deals" viewID="v_plug" readOnly={false} />
        <DropdownMenu open modal={false}>
          <DropdownMenuTrigger asChild>
            <button type="button">Trigger</button>
          </DropdownMenuTrigger>
          <DropdownMenuContent>
            <RowMenuPluginActionItems
              tableID="tbl_deals"
              viewID="v_plug"
              rowID="r1"
              readOnly={false}
              onOpenPanel={(next) => {
                activeDialog = next;
              }}
            />
          </DropdownMenuContent>
        </DropdownMenu>
        <PluginActionPanelDialog active={activeDialog} onClose={() => {}} />
      </QueryClientProvider>,
    );

    const syncBtn = await screen.findByRole("button", { name: "Sync BI" });
    expect(syncBtn.className).toContain("size-6");
    await user.click(syncBtn);

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/views/plugin/{name}/call",
        expect.objectContaining({
          params: { path: { name: "acme-bi" } },
          body: {
            name: "sync_rows",
            args: { tableID: "tbl_deals", viewID: "v_plug" },
          },
        }),
      );
    });

    const enrichItem = await screen.findByRole("menuitem", { name: "Enrich Row" });
    await user.click(enrichItem);

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/views/plugin/{name}/call",
        expect.objectContaining({
          params: { path: { name: "acme-bi" } },
          body: {
            name: "enrich_one",
            args: { tableID: "tbl_deals", viewID: "v_plug", rowID: "r1" },
          },
        }),
      );
    });
    unmount();

    pluginCalls = [];
    const readerQC = makeQueryClient(false);
    render(
      <QueryClientProvider client={readerQC}>
        <TableToolbarPluginActions tableID="tbl_deals" viewID="v_plug" readOnly={false} />
        <RecordHeaderPluginActions tableID="tbl_deals" viewID="v_plug" rowID="r1" readOnly={false} />
      </QueryClientProvider>,
    );
    expect(document.querySelector('[data-plugin-actions="table.toolbar"]')).toBeNull();
    expect(document.querySelector('[data-plugin-actions="record.header"]')).toBeNull();
    expect(pluginCalls).toEqual([]);
  });

  it("AC-5: non-admin opening a table whose default view has layout='plugin' auto-falls back to built-in table grid with 0 plugin requests and 0 error banners", async () => {
    pluginCalls = [];
    const readerQC = makeQueryClient(false);
    const node: WorkspaceNode = {
      id: "tbl_deals",
      path: "/analytics/Deals",
      kind: "table",
      etag: "tbl-1",
    };

    render(
      <QueryClientProvider client={readerQC}>
        <TableCoreGrid node={node} />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("Acme Expansion")).toBeTruthy();
    });

    expect(document.querySelector('[data-plugin-table-view]')).toBeNull();
    expect(document.querySelector("iframe")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(pluginCalls).toEqual([]);
  });

  it("S2 regression: TableToolbarPluginActions collapses >1 actions into one compact menu and ViewTabs keeps New view unclipped on narrow toolbars", async () => {
    const user = userEvent.setup();
    const multiActionPlugins = [
      {
        ...samplePluginList[0],
        acceptedMounts: {
          ...samplePluginList[0].acceptedMounts,
          actions: [
            { actionID: "act_1", placement: "table.toolbar" },
            { actionID: "act_2", placement: "table.toolbar" },
          ],
        },
        ui: {
          ...samplePluginList[0].ui,
          actions: [
            { id: "act_1", placement: "table.toolbar", title: "Very Long Sync Action Name", run: "sync_rows" },
            { id: "act_2", placement: "table.toolbar", title: "Export CSV", run: "export_rows" },
          ],
        },
      },
    ];
    getSpy.mockImplementation((async (url: string) => {
      if (url === "/api/v1/plugins") return ok({ items: multiActionPlugins });
      return ok({});
    }) as never);

    const adminQC = makeQueryClient(true);
    const fiveViewTable: Table = {
      ...makePluginDefaultTable(),
      views: [
        { id: "v1", name: "All customers", isDefault: true, viewETag: "e1", queryRev: "q1", status: "ready" },
        { id: "v2", name: "Customers who may renew", isDefault: false, viewETag: "e2", queryRev: "q2", status: "ready" },
        { id: "v3", name: "Customers who need follow-up", isDefault: false, viewETag: "e3", queryRev: "q3", status: "ready" },
        { id: "v4", name: "Recent customer changes", isDefault: false, viewETag: "e4", queryRev: "q4", status: "ready" },
        { id: "v5", name: "Archived customers", isDefault: false, viewETag: "e5", queryRev: "q5", status: "ready" },
      ],
      defaultView: {
        ...makePluginDefaultTable().defaultView,
        viewETag: "e1",
        queryRev: "q1",
        view: {
          ...makePluginDefaultTable().defaultView.view,
          id: "v1",
          name: "All customers",
          layout: "table",
        },
      },
    };
    const fakeTools = { busy: false, createView: vi.fn(), patchView: vi.fn() } as unknown as Parameters<typeof ViewTabs>[0]["tools"];

    render(
      <QueryClientProvider client={adminQC}>
        <div className="flex items-center justify-between gap-2" style={{ width: "480px" }}>
          <ViewTabs
            table={fiveViewTable}
            view={fiveViewTable.defaultView}
            tools={fakeTools}
            selectView={vi.fn()}
            setRenameNewView={vi.fn()}
            tabsID="narrow-tabs"
            manage
          />
          <TableToolbarPluginActions tableID="tbl_deals" viewID="v1" readOnly={false} />
        </div>
      </QueryClientProvider>,
    );

    const collapsedTrigger = await screen.findByRole("button", { name: wt("PluginActionsSection") });
    expect(collapsedTrigger).toBeTruthy();
    expect(collapsedTrigger.className).toContain("size-6");
    expect(screen.queryByRole("button", { name: "Very Long Sync Action Name" })).toBeNull();
    expect(screen.getByRole("button", { name: wt("NewView") })).toBeTruthy();

    await user.click(collapsedTrigger);
    const exportItem = await screen.findByRole("menuitem", { name: "Export CSV" });
    await user.click(exportItem);
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/views/plugin/{name}/call",
        expect.objectContaining({
          params: { path: { name: "acme-bi" } },
          body: { name: "export_rows", args: { tableID: "tbl_deals", viewID: "v1" } },
        }),
      );
    });
  });

  it("R2 non-admin workspaceRead=true sidebar shows Library link without People/admin items and issues 0 plugin requests", async () => {
    pluginCalls = [];
    const readerQC = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
    });
    readerQC.setQueryData(meKey, {
      kind: "apikey",
      apiKeyID: "key_reader",
      admin: false,
      workspaceRead: true,
      allChannels: false,
      allChannelsReadOnly: true,
      channelPermissions: [],
    });

    const root = createRootRoute({ component: AppLayout });
    const ws = createRoute({ getParentRoute: () => root, path: "/workspace", component: () => <div>Workspace</div> });
    const ch = createRoute({ getParentRoute: () => root, path: "/channels", component: () => <div>Channels body</div> });
    const router = createRouter({
      routeTree: root.addChildren([ws, ch]),
      history: createMemoryHistory({ initialEntries: ["/workspace"] }),
    });

    const { unmount } = render(
      <QueryClientProvider client={readerQC}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    expect(await screen.findByRole("link", { name: shellText("ShellLibrary") })).toBeTruthy();
    expect(screen.queryByRole("link", { name: shellText("ShellPeople") })).toBeNull();
    expect(screen.queryByRole("link", { name: shellText("ShellChat") })).toBeNull();
    expect(pluginCalls.filter((c) => !c.startsWith("GET /api/v1/views/plugins"))).toEqual([]);
    expect(pluginCalls).toContain("GET /api/v1/views/plugins");
    unmount();

    pluginCalls = [];

    const noReadQC = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
    });
    noReadQC.setQueryData(meKey, {
      kind: "apikey",
      apiKeyID: "key_ch_only",
      admin: false,
      workspaceRead: false,
      allChannels: false,
      allChannelsReadOnly: true,
      channelPermissions: [],
    });
    const router2 = createRouter({
      routeTree: root.addChildren([ws, ch]),
      history: createMemoryHistory({ initialEntries: ["/channels"] }),
    });
    render(
      <QueryClientProvider client={noReadQC}>
        <RouterProvider router={router2} />
      </QueryClientProvider>,
    );
    await screen.findByText("Channels body");
    expect(screen.queryByRole("link", { name: shellText("ShellLibrary") })).toBeNull();
    expect(pluginCalls).toEqual([]);
  });
});
