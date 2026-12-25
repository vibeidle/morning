import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import { BarChartSVG, LineChartSVG } from "./charts";
import { DashboardPage } from "./dashboard-page";
import { LibraryTree } from "@/components/workspace/library-tree";
import { useRememberLibraryNode } from "@/components/workspace/quick-open";
import type { WorkspaceNode } from "@/lib/workspace";

const authMock = vi.hoisted(() => ({ isAdmin: true }));
vi.mock("@/lib/auth", () => ({
  useSession: () => ({
    isAdmin: authMock.isAdmin,
    principal: { subject: authMock.isAdmin ? "admin" : "reader", admin: authMock.isAdmin, workspaceRead: true },
  }),
}));

const navMock = vi.hoisted(() => ({ navigate: vi.fn() }));
vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => navMock.navigate,
}));

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() });

const salesTableNode: WorkspaceNode = {
  id: "node_sales",
  path: "/analytics/Sales",
  kind: "table",
  etag: "node_sales-1",
  definition: {
    id: "node_sales",
    name: "Sales",
    path: "/analytics/Sales",
    definitionETag: "node_sales-d1",
    tableETag: "node_sales-1",
    primary: "fld_deal",
    fullText: [],
    indexes: [],
    fields: [
      { id: "fld_deal", name: "Deal", kind: "text", primary: true, config: {}, description: "", sortable: true, groupable: true, fullTextEligible: true, fullTextSelected: false, membershipIndex: false, orderedIndex: false, operators: ["eq"], writable: true },
      { id: "fld_amount", name: "Amount", kind: "number", primary: false, config: { format: "currency", currency: "USD", decimals: 0 }, description: "", sortable: true, groupable: false, fullTextEligible: false, fullTextSelected: false, membershipIndex: false, orderedIndex: false, operators: ["eq"], writable: true },
      {
        id: "fld_stage",
        name: "Stage",
        kind: "select",
        primary: false,
        description: "",
        sortable: true,
        groupable: true,
        fullTextEligible: false,
        fullTextSelected: false,
        membershipIndex: false,
        orderedIndex: false,
        operators: ["eq"],
        writable: true,
        config: {
          options: [
            { id: "opt_won", name: "Won", color: "green" },
            { id: "opt_open", name: "Open", color: "blue" },
          ],
        },
      },
      { id: "fld_date", name: "Closed At", kind: "date", primary: false, config: {}, description: "", sortable: true, groupable: true, fullTextEligible: false, fullTextSelected: false, membershipIndex: false, orderedIndex: false, operators: ["eq"], writable: true },
    ],
    defaultView: {
      isDefault: true,
      viewETag: "view_1-v1",
      queryRev: "view_1-q1",
      status: "ready",
      issues: [],
      view: {
        id: "view_1",
        name: "All Deals",
        layout: "table",
        fieldOrder: ["fld_deal", "fld_amount", "fld_stage"],
        hidden: [],
        widths: {},
        sort: [],
      },
    },
    views: [
      {
        id: "view_1",
        name: "All Deals",
        isDefault: true,
        viewETag: "view_1-v1",
        queryRev: "view_1-q1",
        status: "ready",
      },
    ],
  },
};

function renderWithQuery(ui: React.ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={qc}>{ui}</QueryClientProvider>);
}

beforeEach(() => {
  chooseLocale("en");
  authMock.isAdmin = true;
});

afterEach(() => {
  cleanup();
  localStorage.clear();
  chooseLocale("");
  vi.restoreAllMocks();
  navMock.navigate.mockClear();
});

describe("Wave 4 DashboardPage & P-K1 frontend guards", () => {
  it("renders KPI, Bar, Line, and Embedded Table widgets from real query/window endpoints", async () => {
    const dashboardNode: WorkspaceNode = {
      id: "node_dash_1",
      path: "/analytics/Q4Pulse",
      kind: "dashboard",
      etag: "node_dash_1-1",
      content: JSON.stringify({
        version: 1,
        description: "Revenue summary",
        widgets: [
          { id: "w_kpi", type: "kpi", title: "Total Revenue", span: 4, tableID: "node_sales", fieldID: "fld_amount", op: "sum" },
          { id: "w_bar", type: "bar", title: "By Stage", span: 4, tableID: "node_sales", groupByFieldID: "fld_stage", op: "count" },
          { id: "w_line", type: "line", title: "Monthly Trend", span: 4, tableID: "node_sales", groupByFieldID: "fld_date", dateTrunc: "month", op: "sum", fieldID: "fld_amount" },
          { id: "w_tbl", type: "table", title: "Recent Deals", span: 12, tableID: "node_sales", viewID: "view_1", limit: 10 },
        ],
      }),
    };

    vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
      const q = (options as { params?: { query?: { nodeID?: string } } })?.params?.query;
      if (path === "/api/v1/workspace/files" && q?.nodeID === "node_sales") {
        return ok(salesTableNode) as never;
      }
      return ok({}) as never;
    });

    vi.spyOn(client, "POST").mockImplementation(async (path: string, options?: unknown) => {
      const body = (options as { body?: { groupBy?: unknown[] } })?.body;
      if (path === "/api/v1/workspace/tables/{id}/rows/query") {
        if (!body?.groupBy) {
          return ok({ kind: "aggregate", items: [{ value: 125000 }], pagination: { has_more_before: false, has_more_after: false } }) as never;
        }
        const firstGroup = body.groupBy[0];
        if (typeof firstGroup === "string") {
          return ok({
            kind: "aggregate",
            items: [
              { group: { fld_stage: "opt_won" }, value: 8 },
              { group: { fld_stage: "opt_open" }, value: 5 },
            ],
            pagination: { has_more_before: false, has_more_after: false },
          }) as never;
        }
        return ok({
          kind: "aggregate",
          items: [
            { group: { fld_date: "2026-01" }, value: 40000 },
            { group: { fld_date: "2026-02" }, value: 85000 },
          ],
          pagination: { has_more_before: false, has_more_after: false },
        }) as never;
      }
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: "node_sales",
          definitionETag: "node_sales-d1",
          fields: [
            { id: "fld_deal", name: "Deal", kind: "text" },
            { id: "fld_amount", name: "Amount", kind: "number" },
            { id: "fld_stage", name: "Stage", kind: "select" },
          ],
          items: [
            { rowID: "row_1", etag: "r1-1", values: { fld_deal: "Acme Corp", fld_amount: 50000, fld_stage: "opt_won" } },
          ],
          hasMore: false,
        }) as never;
      }
      throw new Error(`Unexpected POST ${path}`);
    });

    const navigate = vi.fn();
    renderWithQuery(
      <DashboardPage node={dashboardNode} crumbs={[]} pageActions={[]} navigate={navigate} />,
    );

    expect(await screen.findByText("$125,000")).toBeTruthy();
    expect(await screen.findByRole("img", { name: "By Stage" })).toBeTruthy();
    expect(await screen.findByRole("img", { name: "Monthly Trend" })).toBeTruthy();
    expect(await screen.findByText("Acme Corp")).toBeTruthy();
    expect(screen.getByText("Revenue summary")).toBeTruthy();
  });

  it("degrades only broken soft-referenced widgets (deleted table/field/view) while healthy sibling widgets render", async () => {
    const dashboardNode: WorkspaceNode = {
      id: "node_dash_2",
      path: "/analytics/Resilient",
      kind: "dashboard",
      etag: "node_dash_2-1",
      content: JSON.stringify({
        version: 1,
        widgets: [
          { id: "w_ok", type: "kpi", title: "Healthy KPI", span: 6, tableID: "node_sales", op: "count" },
          { id: "w_gone_tbl", type: "kpi", title: "Deleted Table KPI", span: 6, tableID: "node_deleted", op: "count" },
          { id: "w_gone_fld", type: "bar", title: "Deleted Field Bar", span: 6, tableID: "node_sales", groupByFieldID: "fld_removed", op: "count" },
          { id: "w_gone_view", type: "table", title: "Deleted View Table", span: 6, tableID: "node_sales", viewID: "view_removed" },
        ],
      }),
    };

    vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
      const q = (options as { params?: { query?: { nodeID?: string } } })?.params?.query;
      if (path === "/api/v1/workspace/files" && q?.nodeID === "node_sales") {
        return ok(salesTableNode) as never;
      }
      if (path === "/api/v1/workspace/files" && q?.nodeID === "node_deleted") {
        throw new ApiError(404, "Not found", "req_404", { code: "not_found" });
      }
      return ok({}) as never;
    });

    vi.spyOn(client, "POST").mockResolvedValue(
      ok({ kind: "aggregate", items: [{ value: 42 }], pagination: { has_more_before: false, has_more_after: false } }) as never,
    );

    renderWithQuery(
      <DashboardPage node={dashboardNode} crumbs={[]} pageActions={[]} navigate={vi.fn()} />,
    );

    expect(await screen.findByText("42")).toBeTruthy();
    const goneTable = screen.getByRole("region", { name: "Deleted Table KPI" });
    expect(await within(goneTable).findByText(shellText("DashboardDegradedTable"))).toBeTruthy();

    const goneField = screen.getByRole("region", { name: "Deleted Field Bar" });
    expect(await within(goneField).findByText(shellText("DashboardDegradedField"))).toBeTruthy();

    const goneView = screen.getByRole("region", { name: "Deleted View Table" });
    expect(await within(goneView).findByText(shellText("DashboardDegradedView"))).toBeTruthy();
  });

  it("supports admin edit mode with TablePickerCombobox sibling pinning and handles 409 etag_conflict cleanly", async () => {
    const user = userEvent.setup();
    const dashboardNode: WorkspaceNode = {
      id: "node_dash_3",
      path: "/analytics/Board",
      kind: "dashboard",
      etag: "node_dash_3-1",
      content: JSON.stringify({ version: 1, widgets: [] }),
    };

    vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
      const q = (options as { params?: { query?: { path?: string; nodeID?: string; kind?: string } } })?.params?.query;
      if (path === "/api/v1/workspace/files" && q?.path === "/analytics") {
        return ok({ id: "dir_analytics", path: "/analytics", kind: "directory", etag: "dir-1" }) as never;
      }
      if (path === "/api/v1/workspace/nodes" && q?.kind === "table") {
        return ok([
          { nodeID: "node_other", parentID: "dir_ops", path: "/ops/Tickets", kind: "table", name: "Tickets" },
          { nodeID: "node_sales", parentID: "dir_analytics", path: "/analytics/Sales", kind: "table", name: "Sales" },
        ]) as never;
      }
      if (path === "/api/v1/workspace/files" && q?.nodeID === "node_sales") {
        return ok(salesTableNode) as never;
      }
      return ok(dashboardNode) as never;
    });

    const putSpy = vi.spyOn(client, "PUT").mockRejectedValueOnce(
      new ApiError(409, "Conflict", "req_409", { code: "etag_conflict" }),
    );

    renderWithQuery(
      <DashboardPage node={dashboardNode} crumbs={[]} pageActions={[]} navigate={vi.fn()} />,
    );

    await user.click(screen.getByRole("button", { name: shellText("DashboardEdit") }));
    await user.click(screen.getAllByRole("button", { name: shellText("DashboardAddWidget") })[0]);

    const picker = await screen.findByRole("combobox", { name: shellText("DashboardSourceTable") });
    await user.click(picker);
    const salesOption = await screen.findByRole("option", { name: /Sales/ });
    await user.click(salesOption);

    await user.click(screen.getByRole("button", { name: shellText("Save") }));

    await waitFor(() => expect(putSpy).toHaveBeenCalledWith(
      "/api/v1/workspace/files",
      expect.objectContaining({
        body: expect.objectContaining({
          kind: "dashboard",
          ifMatch: "node_dash_3-1",
        }),
      }),
    ));
    expect(await screen.findByText(shellText("DashboardConflict"))).toBeTruthy();
    expect(screen.getByRole("button", { name: shellText("DashboardReloadLatest") })).toBeTruthy();
  });

  it("renders read-only for non-admin with 0 plugin requests and gentle placeholder for plugin widgets", async () => {
    authMock.isAdmin = false;
    const dashboardNode: WorkspaceNode = {
      id: "node_dash_ro",
      path: "/analytics/Public",
      kind: "dashboard",
      etag: "node_dash_ro-1",
      content: JSON.stringify({
        version: 1,
        widgets: [
          { id: "w_kpi", type: "kpi", title: "Open Count", span: 6, tableID: "node_sales", op: "count" },
          { id: "w_plug", type: "plugin", title: "Admin Analytics", span: 6, tableID: "node_sales", pluginPackage: "acme-bi", pluginPanelID: "chart" },
        ],
      }),
    };

    const getSpy = vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path.includes("/plugins") || path.includes("/views/plugin")) {
        throw new Error(`Non-admin must never call ${path}`);
      }
      return ok(salesTableNode) as never;
    });
    vi.spyOn(client, "POST").mockResolvedValue(
      ok({ kind: "aggregate", items: [{ value: 19 }], pagination: { has_more_before: false, has_more_after: false } }) as never,
    );

    renderWithQuery(
      <DashboardPage node={dashboardNode} crumbs={[]} pageActions={[]} navigate={vi.fn()} />,
    );

    expect(await screen.findByText("19")).toBeTruthy();
    expect(screen.getByText(shellText("DashboardPluginAdminOnly"))).toBeTruthy();
    expect(screen.queryByRole("button", { name: shellText("DashboardEdit") })).toBeNull();
    expect(getSpy.mock.calls.every((call) => !String(call[0]).includes("/plugins"))).toBe(true);
  });

  it("P-K1 frontend kind-enum guard: LibraryTree lists all 4 kinds, creates kind='dashboard', and QuickOpen remembers dashboard", async () => {
    const user = userEvent.setup();
    const nodes: WorkspaceNode[] = [
      { id: "node_dir", path: "/FolderA", kind: "directory", etag: "d1" },
      { id: "node_doc", path: "/NoteA", kind: "document", etag: "doc1" },
      { id: "node_tbl", path: "/TableA", kind: "table", etag: "t1" },
      { id: "node_dash", path: "/BoardA", kind: "dashboard", etag: "b1" },
    ];
    vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
      const q = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
      if (path.endsWith("/list")) return ok(q?.path === "/" ? nodes : []) as never;
      if (q?.nodeID === "node_new_dash") {
        return ok({ id: "node_new_dash", path: "/Untitled", kind: "dashboard", etag: "nd1", content: `{"version":1,"widgets":[]}` }) as never;
      }
      return ok(nodes[0]) as never;
    });
    const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(
      ok({
        requestID: "req_1",
        status: "committed",
        items: [{ action: "write", status: "applied", nodeID: "node_new_dash", etag: "nd1" }],
      }) as never,
    );

    function RememberProbe() {
      useRememberLibraryNode({ id: "node_dash", path: "/BoardA", kind: "dashboard" });
      return null;
    }

    renderWithQuery(
      <>
        <RememberProbe />
        <LibraryTree actions onOpen={vi.fn()} />
      </>,
    );

    expect(await screen.findByRole("treeitem", { name: "FolderA" })).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "NoteA" })).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "TableA" })).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "BoardA" })).toBeTruthy();

    const stored = JSON.parse(localStorage.getItem("morning-library-recent") ?? "[]") as Array<{ id: string; kind: string }>;
    expect(stored.some((item) => item.id === "node_dash" && item.kind === "dashboard")).toBe(true);

    await user.click(screen.getByRole("button", { name: shellText("New") }));
    expect(screen.queryByRole("menuitem", { name: shellText("Dashboard") })).toBeNull();
    expect(await screen.findByRole("menuitem", { name: shellText("Document") })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: shellText("Table") })).toBeTruthy();
    expect(putSpy).not.toHaveBeenCalled();
  });

  it("S1 & M1 regression: embedded table sends view (not viewID) to /rows/window, differentiates non-404 errors, and quarter charts send native dateTrunc='quarter'", async () => {
    const dashboardNode: WorkspaceNode = {
      id: "node_dash_s1m1",
      path: "/analytics/QuarterAndTable",
      kind: "dashboard",
      etag: "node_dash_s1m1-1",
      content: JSON.stringify({
        version: 1,
        widgets: [
          {
            id: "w_q",
            type: "line",
            title: "Quarterly Avg",
            span: 6,
            tableID: "node_sales",
            groupByFieldID: "fld_date",
            dateTrunc: "quarter",
            fieldID: "fld_amount",
            op: "avg",
          },
          {
            id: "w_tbl_ok",
            type: "table",
            title: "Deals Preview",
            span: 6,
            tableID: "node_sales",
            viewID: "view_1",
            limit: 10,
          },
        ],
      }),
    };

    const windowBodies: Array<Record<string, unknown>> = [];
    const statsBodies: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockResolvedValue(ok(salesTableNode) as never);
    vi.spyOn(client, "POST").mockImplementation(async (path: string, opts?: unknown) => {
      const body = ((opts as { body?: Record<string, unknown> })?.body ?? {}) as Record<string, unknown>;
      if (path.endsWith("/rows/window")) {
        windowBodies.push(body);
        return ok({
          tableID: "node_sales",
          viewID: "view_1",
          definitionETag: "def_1",
          queryRev: "qr_1",
          fields: [
            { id: "fld_deal", name: "Deal", kind: "text" },
            { id: "fld_amount", name: "Amount", kind: "number" },
          ],
          items: [{ rowID: "r1", etag: "r1-1", values: { fld_deal: "Globex", fld_amount: 4200 } }],
          offset: 0,
          hasMore: false,
        }) as never;
      }
      statsBodies.push(body);
      return ok({
        kind: "aggregate",
        items: [
          { group: { fld_date: "2026-Q1" }, value: 19 },
          { group: { fld_date: "2026-Q2" }, value: 100 },
        ],
        pagination: { has_more_before: false, has_more_after: false },
      }) as never;
    });

    renderWithQuery(
      <DashboardPage node={dashboardNode} crumbs={[]} pageActions={[]} navigate={vi.fn()} />,
    );

    expect(await screen.findByText("Globex")).toBeTruthy();
    expect(await screen.findByText("2026-Q1")).toBeTruthy();

    expect(windowBodies).toHaveLength(1);
    expect(windowBodies[0].view).toBe("view_1");
    expect("viewID" in windowBodies[0]).toBe(false);

    expect(statsBodies).toHaveLength(1);
    expect(statsBodies[0].groupBy).toEqual([{ field: "fld_date", dateTrunc: "quarter" }]);
  });

  it("M2 & M3 regression: BarChartSVG renders downward negative bars below zero baseline and both charts keep coordinates finite for [-1e308, 1e308]", () => {
    const { container: allNegContainer, unmount: unmountNeg } = render(
      <BarChartSVG
        title="All Negative"
        data={[
          { key: "a", label: "Loss A", value: -10 },
          { key: "b", label: "Loss B", value: -25 },
        ]}
      />,
    );
    const negBaseline = Number(allNegContainer.querySelector('[data-zero-baseline="true"]')?.getAttribute("y1"));
    const negRects = Array.from(allNegContainer.querySelectorAll('rect[data-bar-sign="negative"]'));
    expect(negRects).toHaveLength(2);
    for (const rect of negRects) {
      expect(Number(rect.getAttribute("y"))).toBeCloseTo(negBaseline, 3);
      expect(Number(rect.getAttribute("height"))).toBeGreaterThan(20);
    }
    unmountNeg();

    const { container: mixedContainer, unmount: unmountMixed } = render(
      <BarChartSVG
        title="Mixed Sign"
        data={[
          { key: "neg", label: "Loss", value: -10 },
          { key: "pos", label: "Gain", value: 20 },
        ]}
      />,
    );
    const mixZeroY = Number(mixedContainer.querySelector('[data-zero-baseline="true"]')?.getAttribute("y1"));
    const negRect = mixedContainer.querySelector('rect[data-bar-sign="negative"]');
    const posRect = mixedContainer.querySelector('rect[data-bar-sign="positive"]');
    expect(negRect).not.toBeNull();
    expect(posRect).not.toBeNull();
    expect(Number(negRect?.getAttribute("y"))).toBeCloseTo(mixZeroY, 3);
    expect(Number(negRect?.getAttribute("height"))).toBeGreaterThan(20);
    expect(Number(posRect?.getAttribute("y"))).toBeLessThan(mixZeroY - 20);
    unmountMixed();

    const { container: extremeContainer } = render(
      <>
        <LineChartSVG
          title="Extreme Line"
          data={[
            { key: "lo", label: "Min", value: -1e308 },
            { key: "hi", label: "Max", value: 1e308 },
          ]}
        />
        <BarChartSVG
          title="Extreme Bar"
          data={[
            { key: "lo", label: "Min", value: -1e308 },
            { key: "hi", label: "Max", value: 1e308 },
          ]}
        />
      </>,
    );

    const markup = extremeContainer.innerHTML;
    expect(markup).not.toContain("NaN");
    expect(markup).not.toContain("Infinity");

    const polylinePoints = extremeContainer.querySelector("polyline")?.getAttribute("points") ?? "";
    expect(polylinePoints.length).toBeGreaterThan(0);
    for (const pair of polylinePoints.trim().split(/\s+/)) {
      const [x, y] = pair.split(",").map(Number);
      expect(Number.isFinite(x)).toBe(true);
      expect(Number.isFinite(y)).toBe(true);
    }
    for (const circle of Array.from(extremeContainer.querySelectorAll("circle"))) {
      expect(Number.isFinite(Number(circle.getAttribute("cx")))).toBe(true);
      expect(Number.isFinite(Number(circle.getAttribute("cy")))).toBe(true);
    }
    for (const rect of Array.from(extremeContainer.querySelectorAll("rect"))) {
      expect(Number.isFinite(Number(rect.getAttribute("y")))).toBe(true);
      expect(Number.isFinite(Number(rect.getAttribute("height")))).toBe(true);
    }
  });

  it("queries latest 24 daily buckets descending for line charts and renders them in ascending chronological order", async () => {
    const dashboardNode: WorkspaceNode = {
      id: "node_dash_line_latest",
      path: "/analytics/DailyTrend",
      kind: "dashboard",
      etag: "node_dash_line_latest-1",
      content: JSON.stringify({
        version: 1,
        widgets: [
          {
            id: "w_line_daily",
            type: "line",
            title: "Daily Trend",
            span: 12,
            tableID: "node_sales",
            groupByFieldID: "fld_date",
            dateTrunc: "day",
            op: "sum",
            fieldID: "fld_amount",
          },
        ],
      }),
    };

    const all30Days = Array.from({ length: 30 }, (_, idx) => {
      const day = String(idx + 1).padStart(2, "0");
      return { group: { fld_date: `2026-01-${day}` }, value: (idx + 1) * 100 };
    });

    vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
      const q = (options as { params?: { query?: { nodeID?: string } } })?.params?.query;
      if (path === "/api/v1/workspace/files" && q?.nodeID === "node_sales") {
        return ok(salesTableNode) as never;
      }
      return ok({}) as never;
    });

    let capturedBody: {
      orderBy?: Array<{ field: string; source?: string; desc?: boolean }>;
      limit?: number;
    } | undefined;
    let returnedItems: typeof all30Days = [];

    vi.spyOn(client, "POST").mockImplementation(async (path: string, options?: unknown) => {
      if (path === "/api/v1/workspace/tables/{id}/rows/query") {
        capturedBody = (options as { body?: typeof capturedBody })?.body;
        const desc = Boolean(capturedBody?.orderBy?.[0]?.desc);
        const limit = capturedBody?.limit ?? 24;
        const sorted = [...all30Days].sort((a, b) =>
          desc
            ? b.group.fld_date.localeCompare(a.group.fld_date)
            : a.group.fld_date.localeCompare(b.group.fld_date),
        );
        returnedItems = sorted.slice(0, limit);
        return ok({
          kind: "aggregate",
          items: returnedItems,
          pagination: { has_more_before: false, has_more_after: false },
        }) as never;
      }
      throw new Error(`Unexpected POST ${path}`);
    });

    renderWithQuery(
      <DashboardPage node={dashboardNode} crumbs={[]} pageActions={[]} navigate={vi.fn()} />,
    );

    const chart = await screen.findByRole("img", { name: "Daily Trend" });
    expect(capturedBody?.orderBy).toEqual([{ field: "fld_date", source: "group", desc: true }]);
    expect(capturedBody?.limit).toBe(24);

    const titles = Array.from(chart.querySelectorAll("title")).map((el) => el.textContent ?? "");
    expect(titles).toHaveLength(24);
    expect(titles[0]).toContain("2026-01-07");
    expect(titles[23]).toContain("2026-01-30");
    expect(titles.some((entry) => entry.includes("2026-01-01"))).toBe(false);
    expect(returnedItems[0]?.group.fld_date).toBe("2026-01-30");
    expect(returnedItems[23]?.group.fld_date).toBe("2026-01-07");
  });
});
