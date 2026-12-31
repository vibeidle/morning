// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TableCoreGrid } from "@/components/table/grid";
import { AUTO_LONG_TEXT_SAMPLE_LIMIT } from "@/components/table/record-page";
import { DocumentEditor } from "@/components/workspace/document";
import { FieldConfigForm } from "@/components/workspace/field-config-form";
import { LibraryShell } from "@/components/workspace/library-shell";
import { TableSettings } from "@/components/workspace/table-settings";
import { TableSettingsSaveQueue } from "@/components/workspace/table-settings-queue";
import { useTableTools } from "@/components/workspace/definition";
import { client } from "@/lib/api";
import type { FieldInfo, Table, View } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { shellText, tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";

const routeMock = vi.hoisted(() => ({ pathname: "/workspace", searchStr: "", navigate: vi.fn() }));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  Outlet: () => <div />,
  useBlocker: () => {},
  useElementScrollRestoration: () => undefined,
  useLocation: () => ({ pathname: routeMock.pathname, searchStr: routeMock.searchStr }),
  useRouterState: ({ select }: { select?: (s: { location: { pathname: string; searchStr: string } }) => unknown } = {}) => {
    const state = { location: { pathname: routeMock.pathname, searchStr: routeMock.searchStr } };
    return select ? select(state) : state;
  },
  useNavigate: () => routeMock.navigate,
  useRouter: () => ({
    navigate: routeMock.navigate,
    history: { subscribe: () => () => {} },
    state: { location: { href: "/workspace", pathname: routeMock.pathname, searchStr: routeMock.searchStr, state: {} } },
  }),
  Link: ({ children, to, ...rest }: { children: React.ReactNode; to: string }) => <a href={to} {...rest}>{children}</a>,
}));

vi.mock("@/lib/auth", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/auth")>()),
  useSession: () => ({ user: { kind: "apikey", admin: true, workspaceRead: true }, isAdmin: true }),
  useOptionalAdmin: () => true,
}));

vi.mock("@/lib/channels", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/channels")>()),
  useChannels: () => ({ data: [] }),
}));

function ok(data: unknown) {
  return {
    data: { code: "ok", data },
    response: new Response(JSON.stringify({ code: "ok", data }), {
      status: 200,
      headers: { "content-type": "application/json" },
    }),
  } as never;
}

describe("P0-A direct fixes (N1, N4, N5, X2, X3, X4, X5)", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  });

  afterEach(() => {
    cleanup();
    chooseLocale("");
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("N1: preserves newlines when editing multiline summary in DocumentEditor and saves on Ctrl+Enter or blur", async () => {
    const patches: Array<{ description?: string }> = [];
    vi.spyOn(client, "GET").mockImplementation(async (endpoint) => {
      if (endpoint === "/api/v1/workspace/backlinks") return ok({ items: [], total: 0, hasMore: false });
      return ok({});
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/files/meta") {
        const body = (options as { body: { description?: string } }).body;
        patches.push(body);
        return ok({
          id: "wsn_doc_ml",
          path: "/Docs/Multiline",
          kind: "document",
          description: body.description ?? "",
          tags: [],
        });
      }
      return ok({});
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <DocumentEditor
          initial={{
            id: "wsn_doc_ml",
            path: "/Docs/Multiline",
            kind: "document",
            etag: "et_1",
            content: "# Doc\n",
            description: "第一行摘要\n第二行摘要",
            tags: [],
            updatedAt: "2026-12-31T08:00:00Z",
          }}
          readOnly={false}
          renderHeader={() => null}
          navigate={() => {}}
        />
      </QueryClientProvider>,
    );

    const textarea = screen.getByLabelText(shellText("LibrarySummaryLabel")) as HTMLTextAreaElement;
    expect(textarea.tagName).toBe("TEXTAREA");
    expect(textarea.value).toBe("第一行摘要\n第二行摘要");

    fireEvent.keyDown(textarea, { key: "Enter" });
    expect(patches).toHaveLength(0);

    fireEvent.change(textarea, { target: { value: "第一行摘要已改\n第二行摘要" } });
    fireEvent.keyDown(textarea, { key: "Enter", ctrlKey: true });
    fireEvent.blur(textarea);

    await waitFor(() => expect(patches).toHaveLength(1));
    expect(patches[0].description).toBe("第一行摘要已改\n第二行摘要");
  });

  it("N4: LibraryShell uses /workspace/summary exclusively for rail counts and sends zero legacy document/table /workspace/nodes queries", async () => {
    const nodeQueries: Array<{ kind?: string }> = [];
    vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/summary") {
        return {
          error: { message: "unavailable" },
          response: new Response(JSON.stringify({ message: "unavailable" }), { status: 500 }),
        } as never;
      }
      if (endpoint === "/api/v1/workspace/nodes") {
        const q = ((options as { params?: { query?: { kind?: string } } } | undefined)?.params?.query ?? {}) as { kind?: string };
        nodeQueries.push(q);
        return ok([]);
      }
      return ok({});
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <LibraryShell />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(nodeQueries.some((q) => q.kind === "directory")).toBe(true));
    expect(nodeQueries.some((q) => q.kind === "document" || q.kind === "table")).toBe(false);
    const nav = screen.getByRole("navigation", { name: shellText("LibraryViewsAria") });
    expect(nav.textContent).not.toContain("200+");
  });

  it("N5 & X5: FieldConfigForm samples AUTO_LONG_TEXT_SAMPLE_LIMIT (50) rows and clears kind/configKeys dirty flags on cancel conversion", async () => {
    const user = userEvent.setup();
    const windowLimits: number[] = [];
    vi.spyOn(client, "POST").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/tables/{id}/rows/window") {
        const body = (options as { body: { limit?: number } }).body;
        if (typeof body.limit === "number") windowLimits.push(body.limit);
        return ok({
          kind: "window",
          tableID: tableFixture.id,
          definitionETag: tableFixture.definitionETag,
          fields: [],
          items: [],
          total: 0,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({});
    });

    const baseField: FieldInfo = {
      id: "fld_notes",
      name: "Notes",
      kind: "text",
      description: "",
      primary: false,
      writable: true,
      sortable: true,
      groupable: false,
      orderedIndex: true,
      membershipIndex: false,
      fullTextEligible: true,
      fullTextSelected: true,
      operators: ["eq", "contains"],
      config: { display: "auto" },
    };
    const tbl: Table = {
      ...tableFixture,
      fields: [tableFixture.fields[0], baseField],
    };
    const queue = new TableSettingsSaveQueue({
      getDefinitionETag: () => tbl.definitionETag,
      readLatestTable: async () => tbl,
      onAfterCommit: async () => tbl,
    });
    const fakeTools = {
      busy: false,
      write: { state: { phase: "idle" } },
      previewFieldEdit: vi.fn(),
      commitFieldEdit: vi.fn(),
    } as never;

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <FieldConfigForm table={tbl} field={baseField} tools={fakeTools} rowsKey="r1" saveQueue={queue} inline />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(windowLimits).toContain(AUTO_LONG_TEXT_SAMPLE_LIMIT));
    expect(AUTO_LONG_TEXT_SAMPLE_LIMIT).toBe(50);

    const kindSelect = screen.getByRole("combobox", { name: "字段类型" });
    await user.click(kindSelect);
    await user.click(await screen.findByRole("option", { name: /数字/ }));

    const cancelBtn = await screen.findByRole("button", { name: wt("Cancel") });
    await user.click(cancelBtn);

    const updatedField: FieldInfo = { ...baseField, kind: "url", config: {} };
    rerender(
      <QueryClientProvider client={qc}>
        <FieldConfigForm table={{ ...tbl, fields: [tbl.fields[0], updatedField] }} field={updatedField} tools={fakeTools} rowsKey="r2" saveQueue={queue} inline />
      </QueryClientProvider>,
    );

    expect(screen.getByRole("combobox", { name: "字段类型" }).textContent).toMatch(/网址|链接|URL/i);
  });

  it("X2: creating a new Board view inherits current view hidden columns and fieldOrder while unmasking primary and groupByFieldID", async () => {
    const createdBodies: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "POST").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/tables/{id}/views") {
        const body = (options as { body: Record<string, unknown> }).body;
        createdBodies.push(body);
        return ok({
          status: "committed",
          committed: true,
          requestID: body.requestID,
          items: [{ nodeID: "orders", action: "createView", status: "applied", viewID: "v_new", viewETag: "vn_1" }],
        });
      }
      return ok({});
    });

    const tbl: Table = {
      ...tableFixture,
      fields: [
        tableFixture.fields[0],
        { ...tableFixture.fields[1], id: "f_status", name: "Status", kind: "select", config: { options: [{ id: "o1", name: "Open", color: "blue" }] } },
        { ...tableFixture.fields[1], id: "f_hidden_msg", name: "HiddenMsg", kind: "message", config: {} },
      ],
    };
    const primaryID = tbl.primary!;
    const currentView: View = {
      view: {
        id: "v1",
        name: "Table",
        layout: "table",
        fieldOrder: ["f_hidden_msg", primaryID, "f_status"],
        hidden: ["f_hidden_msg", "f_status"],
        widths: {},
        sort: [],
      },
      isDefault: true,
      issues: [],
      status: "ready",
      viewETag: "ve1",
      queryRev: "qr1",
    };

    function Harness() {
      const tools = useTableTools(tbl, currentView, false, async () => tbl, () => {});
      return (
        <button
          type="button"
          onClick={() => tools.createView(undefined, false, currentView, { layout: "board", groupByFieldID: "f_status" })}
        >
          CreateBoard
        </button>
      );
    }

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <Harness />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "CreateBoard" }));
    await waitFor(() => expect(createdBodies).toHaveLength(1));
    expect(createdBodies[0].fieldOrder).toEqual(["f_hidden_msg", tbl.primary, "f_status"]);
    expect(createdBodies[0].hidden).toEqual(["f_hidden_msg"]);
  });

  it("X3: TableSettingsDialog renders actual view layout icons for non-current board and calendar views", async () => {
    const user = userEvent.setup();
    const tbl: Table = {
      ...tableFixture,
      views: [
        { id: "default", name: "全部", isDefault: true, status: "ready", viewETag: "dv1", queryRev: "dq1" },
        { id: "v_board", name: "看板 1", isDefault: false, status: "ready", viewETag: "bv1", queryRev: "bq1" },
        { id: "v_cal", name: "日历 1", isDefault: false, status: "ready", viewETag: "cv1", queryRev: "cq1" },
      ],
    };

    vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/tables/{id}/views/{vid}") {
        const vid = (options as { params: { path: { vid: string } } }).params.path.vid;
        const layout = vid === "v_board" ? "board" : vid === "v_cal" ? "calendar" : "table";
        const summary = tbl.views.find((v) => v.id === vid)!;
        return ok({
          view: { id: vid, name: summary.name, layout, fieldOrder: tbl.fields.map((f) => f.id), hidden: [], widths: {}, sort: [] },
          status: "ready",
          viewETag: summary.viewETag,
          queryRev: summary.queryRev,
        });
      }
      return ok({});
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <TableSettings
          initialTab="views"
          table={tbl}
          view={tbl.defaultView}
          tools={{ busy: false, close: () => {}, write: { state: { phase: "idle" } } } as never}
          rowsKey="r1"
        />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(document.querySelector('[data-settings-view-layout="board"]')).toBeTruthy();
      expect(document.querySelector('[data-settings-view-layout="calendar"]')).toBeTruthy();
    });
    const boardRow = document.querySelector('[data-settings-view-layout="board"]') as HTMLElement;
    expect(boardRow.querySelector("svg")?.getAttribute("class")).toContain("lucide-columns-3");
    const calRow = document.querySelector('[data-settings-view-layout="calendar"]') as HTMLElement;
    expect(calRow.querySelector("svg")?.getAttribute("class")).toContain("lucide-calendar");
    await user.keyboard("{Escape}");
  });

  it("X4: status bar displays unfiltered total count and switches to filtered / total when a filter is active", async () => {
    const tblFiltered: Table = structuredClone(tableFixture);
    tblFiltered.defaultView.view.filter = { field: "amount", op: "gt", value: 10 };

    vi.spyOn(client, "GET").mockImplementation(async (endpoint) => {
      if (endpoint === "/api/v1/workspace/tables/{id}") return ok(tblFiltered);
      if (endpoint === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(tblFiltered.defaultView);
      return ok({});
    });
    vi.spyOn(client, "POST").mockImplementation(async (_endpoint, options) => {
      const body = (options as { body: { fields?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: 71 }], pagination: { has_more_before: false, has_more_after: false } });
      }
      return ok({
        kind: "window",
        tableID: tblFiltered.id,
        definitionETag: tblFiltered.definitionETag,
        viewID: "default",
        viewETag: tblFiltered.defaultView.viewETag,
        queryRev: tblFiltered.defaultView.queryRev,
        fields: fieldHeaders(tblFiltered, body.fields ?? []),
        items: [{ rowID: "r1", etag: "e1", values: { name: "Filtered Row", amount: 50 } }],
        total: 71,
        offset: 0,
        hasMore: true,
        nextOffset: 1,
      });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid node={{ ...gridNode, itemCount: 1434 }} />
      </QueryClientProvider>,
    );

    await screen.findByText("Filtered Row");
    const statusBar = document.querySelector("[data-table-status-bar]") as HTMLElement;
    expect(statusBar.textContent).toContain("筛选后 71 / 1,434 条");
  });
});
