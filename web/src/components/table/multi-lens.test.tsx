import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import type { Row, Table } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode } from "@/test/row-fixtures";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import { TableCoreGrid } from "./grid";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;
const okJSON = (data: unknown, headers?: HeadersInit) => ({ data: { code: "ok", data }, response: new Response(null, { headers }) }) as never;

function multiLensTable(): Table {
  const fields: Table["fields"] = [
    { id: "fld_title", name: "Title", kind: "text", description: "", writable: true, sortable: true, groupable: false, operators: ["eq", "contains"], fullTextEligible: true, fullTextSelected: true, orderedIndex: true, membershipIndex: false, config: {} },
    { id: "fld_summary", name: "Summary", kind: "text", description: "", writable: true, sortable: false, groupable: false, operators: ["contains"], fullTextEligible: true, fullTextSelected: false, orderedIndex: false, membershipIndex: false, config: {} },
    { id: "fld_status", name: "Status", kind: "select", description: "", writable: true, sortable: true, groupable: true, operators: ["eq", "in", "isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { options: [{ id: "opt_todo", name: "Todo", color: "gray" }, { id: "opt_doing", name: "Doing", color: "blue" }, { id: "opt_done", name: "Done", color: "green" }] } },
    { id: "fld_budget", name: "Budget", kind: "number", description: "", writable: true, sortable: true, groupable: false, operators: ["eq", "gt"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { format: "plain" } },
    { id: "fld_due", name: "Due", kind: "date", description: "", writable: true, sortable: true, groupable: false, operators: ["eq", "gt"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: {} },
    { id: "fld_owner", name: "Owner", kind: "identity", description: "", writable: true, sortable: false, groupable: false, operators: ["eq", "hasAny"], fullTextEligible: false, fullTextSelected: false, orderedIndex: false, membershipIndex: true, config: { multiple: true } },
    { id: "fld_evidence", name: "Evidence", kind: "message", description: "", writable: true, sortable: false, groupable: false, operators: ["hasAny"], fullTextEligible: false, fullTextSelected: false, orderedIndex: false, membershipIndex: true, config: { multiple: true } },
  ];
  const fieldOrder = fields.map(field => field.id);
  const tableView = {
    isDefault: true,
    status: "ready",
    viewETag: "v_table_1",
    queryRev: "v_table_q1",
    issues: [],
    view: { id: "view_table", name: "All items", layout: "table" as const, fieldOrder, hidden: [], widths: {}, sort: [] },
  };
  return {
    id: "orders",
    path: "/Items.data",
    name: "Items",
    primary: "fld_title",
    definitionETag: "def_1",
    tableETag: "tbl_1",
    fields,
    views: [
      { id: "view_table", name: "All items", viewETag: "v_table_1", queryRev: "v_table_q1", isDefault: true, status: "ready" },
      { id: "view_board", name: "Kanban", viewETag: "v_board_1", queryRev: "v_board_q1", isDefault: false, status: "ready" },
      { id: "view_timeline", name: "Timeline", viewETag: "v_timeline_1", queryRev: "v_timeline_q1", isDefault: false, status: "ready" },
    ],
    defaultView: tableView,
    indexes: [],
    fullText: ["fld_title"],
  };
}

const sampleRefs: WorkspaceRefs = {
  identities: {
    "morning://channels/ch_1/contacts/u_alice": { kind: "contact", name: "Alice", channelID: "ch_1", sourceID: "u_alice" },
  },
  sessions: {
    "morning://channels/ch_1/sessions/ses_1": { channelID: "ch_1", sessionID: "ses_1", name: "" },
  },
};

const sampleRows: Row[] = [
  {
    rowID: "r1",
    etag: "e1",
    values: {
      fld_title: "Ship Wave 2",
      fld_summary: "Deliver Board, Timeline, and EvidencePeek",
      fld_status: "opt_todo",
      fld_budget: 100,
      fld_due: "2026-12-10",
      fld_owner: ["morning://channels/ch_1/contacts/u_alice"],
      fld_evidence: ["morning://channels/ch_1/sessions/ses_1/messages/msg_1"],
    },
  },
  {
    rowID: "r2",
    etag: "e2",
    values: {
      fld_title: "Polish stats bar",
      fld_summary: "Backfill zero options",
      fld_status: "opt_doing",
      fld_budget: 50,
      fld_due: "2026-12-09",
    },
  },
  {
    rowID: "r3",
    etag: "e3",
    values: {
      fld_title: "Unassigned note",
      fld_summary: "Needs triage",
      fld_budget: 25,
      fld_due: "2026-12-08",
    },
  },
];

beforeEach(() => {
  chooseLocale("en");
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    width: 900,
    height: 600,
    top: 0,
    left: 0,
    right: 900,
    bottom: 600,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  });
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

it("BoardView queries lanes independently in parallel, supports card-menu and drag moves, and refreshes stats", async () => {
  const user = userEvent.setup();
  const table = multiLensTable();
  const boardView = {
    isDefault: false,
    status: "ready",
    viewETag: "v_board_1",
    queryRev: "v_board_q1",
    issues: [],
    view: {
      id: "view_board",
      name: "Kanban",
      layout: "board" as const,
      groupByFieldID: "fld_status",
      fieldOrder: table.fields.map(f => f.id),
      hidden: [],
      widths: {},
      sort: [],
      filter: { field: "fld_budget", op: "gt", value: 0 },
    },
  };
  const rows = structuredClone(sampleRows);
  const laneQueries: Array<{ filter: unknown; limit?: number }> = [];
  const patchUpdates: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(boardView);
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; groupBy?: string[]; filter?: { op?: string; field?: string; value?: string; args?: Array<{ field?: string; op?: string; value?: string }> }; fields?: string[]; limit?: number } }).body;
    if (body.aggregate) {
      if (body.groupBy) {
        const counts = new Map<string | null, number>();
        for (const r of rows) {
          const val = typeof r.values.fld_status === "string" ? r.values.fld_status : null;
          counts.set(val, (counts.get(val) ?? 0) + 1);
        }
        return ok({
          kind: "aggregate",
          items: [...counts.entries()].map(([val, count]) => ({ group: val === null ? {} : { fld_status: val }, count })),
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      const sum = rows.reduce((acc, r) => acc + Number(r.values.fld_budget ?? 0), 0);
      return ok({ kind: "aggregate", items: [{ total: rows.length, sum_fld_budget: sum }], pagination: { has_more_before: false, has_more_after: false } });
    }
    laneQueries.push({ filter: body.filter, limit: body.limit });
    const leaf = body.filter?.op === "and" ? body.filter.args?.find(arg => arg.field === "fld_status") : body.filter;
    const matched = rows.filter(r => {
      if (leaf?.op === "isEmpty") return r.values.fld_status == null;
      if (leaf?.op === "eq") return r.values.fld_status === leaf.value;
      return true;
    }).map(r => ({
      ...r,
      values: Object.fromEntries(Object.entries(r.values).filter(([k]) => (body.fields ?? []).includes(k))),
    }));
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      fields: fieldHeaders(table, body.fields ?? []),
      refs: sampleRefs,
      items: matched,
      total: matched.length,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { updates: Array<{ row: string; set?: Record<string, unknown>; unset?: string[]; expect?: Record<string, unknown>; expectMissing?: string[] }> } }).body;
    const update = body.updates[0];
    patchUpdates.push(update);
    const target = rows.find(r => r.rowID === update.row);
    if (target) {
      if (update.set) Object.assign(target.values, update.set);
      for (const field of update.unset ?? []) delete target.values[field];
    }
    return ok({ status: "committed", items: [{ rowID: update.row, action: "update", status: "applied" }] });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <TableCoreGrid node={gridNode} viewID="view_board" />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  const todoLane = await screen.findByRole("region", { name: "Todo" });
  const doingLane = screen.getByRole("region", { name: "Doing" });
  const doneLane = screen.getByRole("region", { name: "Done" });
  const uncategorizedLane = screen.getByRole("region", { name: wt("Uncategorized") });

  expect(await within(todoLane).findByText("Ship Wave 2")).toBeTruthy();
  expect(await within(doingLane).findByText("Polish stats bar")).toBeTruthy();
  expect(await within(uncategorizedLane).findByText("Unassigned note")).toBeTruthy();
  expect(laneQueries.filter(q => q.limit === 50)).toHaveLength(4);
  expect(laneQueries.some(q => JSON.stringify(q.filter).includes('"op":"and"') && JSON.stringify(q.filter).includes('"opt_todo"'))).toBe(true);
  expect(laneQueries.some(q => JSON.stringify(q.filter).includes('"op":"isEmpty"'))).toBe(true);

  await user.click(within(todoLane).getByRole("button", { name: `${wt("MoveToLane")} · Ship Wave 2` }));
  await user.click(await screen.findByRole("menuitem", { name: "Done" }));

  await waitFor(() => expect(patchUpdates).toHaveLength(1));
  expect(patchUpdates[0]).toEqual({
    row: "r1",
    set: { fld_status: "opt_done" },
    expect: { fld_status: "opt_todo" },
  });
  expect(await within(doneLane).findByText("Ship Wave 2")).toBeTruthy();

  const doingCard = within(doingLane).getByText("Polish stats bar").closest("article")!;
  const makeTransfer = () => ({
    data: {} as Record<string, string>,
    get types() { return Object.keys(this.data); },
    setData(k: string, v: string) { this.data[k] = v; },
    getData(k: string) { return this.data[k] ?? ""; },
    effectAllowed: "move",
    dropEffect: "move",
  });

  const cancelledTransfer = makeTransfer();
  fireEvent.dragStart(doingCard, { dataTransfer: cancelledTransfer });
  fireEvent.dragEnd(doingCard, { dataTransfer: cancelledTransfer });

  const externalTransfer = makeTransfer();
  externalTransfer.setData("text/plain", "external dragged text");
  fireEvent.dragOver(doneLane, { dataTransfer: externalTransfer });
  fireEvent.drop(doneLane, { dataTransfer: externalTransfer });
  expect(patchUpdates).toHaveLength(1);

  const transfer = makeTransfer();
  fireEvent.dragStart(doingCard, { dataTransfer: transfer });
  fireEvent.dragOver(doneLane, { dataTransfer: transfer });
  fireEvent.drop(doneLane, { dataTransfer: transfer });
  fireEvent.dragEnd(doingCard, { dataTransfer: transfer });

  await waitFor(() => expect(patchUpdates).toHaveLength(2));
  expect(patchUpdates[1]).toEqual({
    row: "r2",
    set: { fld_status: "opt_done" },
    expect: { fld_status: "opt_doing" },
  });
});

it("renders view_needs_repair banner for deleted groupByFieldID and repairs via 1-click picker without crashing", async () => {
  const user = userEvent.setup();
  const table = multiLensTable();
  table.views[1].status = "needsRepair";
  table.views[1].viewETag = "v_board_broken";
  const brokenBoardView = {
    isDefault: false,
    status: "needsRepair",
    viewETag: "v_board_broken",
    queryRev: "v_board_q1",
    issues: [{ lastName: "Old Stage", fieldID: "fld_deleted", fieldPath: "/groupByFieldID", reason: "unknown_field" }],
    view: {
      id: "view_board",
      name: "Kanban",
      layout: "board" as const,
      groupByFieldID: "fld_deleted",
      fieldOrder: table.fields.map(f => f.id),
      hidden: [],
      widths: {},
      sort: [],
    },
  };
  const patched: unknown[] = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(brokenBoardView);
    throw new Error(`Unexpected GET ${path}`);
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { groupByFieldID?: string; requestID?: string } }).body;
    patched.push(body);
    table.views[1].status = "ready";
    table.views[1].viewETag = "v_board_fixed";
    table.views[1].queryRev = "v_board_q2";
    brokenBoardView.status = "ready";
    brokenBoardView.viewETag = "v_board_fixed";
    brokenBoardView.queryRev = "v_board_q2";
    brokenBoardView.issues = [];
    brokenBoardView.view.groupByFieldID = body.groupByFieldID ?? "fld_status";
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "updateView", status: "applied", viewID: "view_board", viewETag: "v_board_fixed" }] });
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; fields?: string[] } }).body;
    if (body.aggregate) return ok({ kind: "aggregate", items: [{ total: 0 }], pagination: { has_more_before: false, has_more_after: false } });
    return ok({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [], total: 0, pagination: { has_more_before: false, has_more_after: false } });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <TableCoreGrid node={gridNode} viewID="view_board" />
    </QueryClientProvider>,
  );

  expect(await screen.findByText(wt("RepairBoardGroupHint"))).toBeTruthy();
  const picker = screen.getByRole("combobox", { name: wt("GroupByField") });
  expect(picker.textContent).toContain("Status");
  await user.click(screen.getByRole("button", { name: wt("RepairApply") }));

  await waitFor(() => expect(patched).toHaveLength(1));
  expect(patched[0]).toMatchObject({ groupByFieldID: "fld_status" });
  expect(await screen.findByRole("region", { name: "Todo" })).toBeTruthy();
});

it("TimelineView renders reverse-chronological stream and clicking evidence chip opens EvidencePeek", async () => {
  const user = userEvent.setup();
  const table = multiLensTable();
  const timelineView = {
    isDefault: false,
    status: "ready",
    viewETag: "v_timeline_1",
    queryRev: "v_timeline_q1",
    issues: [],
    view: {
      id: "view_timeline",
      name: "Timeline",
      layout: "timeline" as const,
      dateFieldID: "fld_due",
      fieldOrder: table.fields.map(f => f.id),
      hidden: [],
      widths: {},
      sort: [],
    },
  };
  let timelineSort: unknown;

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(timelineView);
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const target = { id: "msg_1", channelID: "ch_1", sessionID: "ses_1", senderName: "Alice", content: "Original quote from chat", time: "2026-12-08T10:00:00Z", type: "text", isSelf: false };
      return okJSON({ target, items: [target] });
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; fields?: string[]; sort?: unknown } }).body;
    if (body.aggregate) return ok({ kind: "aggregate", items: [{ total: 2 }], pagination: { has_more_before: false, has_more_after: false } });
    timelineSort = body.sort;
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      fields: fieldHeaders(table, body.fields ?? []),
      refs: sampleRefs,
      items: sampleRows.slice(0, 2).map(row => ({
        ...row,
        values: Object.fromEntries(Object.entries(row.values).filter(([k]) => (body.fields ?? []).includes(k))),
      })),
      total: 2,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <TableCoreGrid node={gridNode} viewID="view_timeline" />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Ship Wave 2")).toBeTruthy();
  expect(screen.getByText("Deliver Board, Timeline, and EvidencePeek")).toBeTruthy();
  expect(screen.getByText("2026-12-10")).toBeTruthy();
  expect(timelineSort).toEqual([{ field: "fld_due", desc: true }]);

  await user.click(screen.getByRole("button", { name: wt("SourceMessage") }));
  const peek = await screen.findByRole("dialog", { name: wt("EvidencePeekTitle") });
  expect(await within(peek).findByText("Original quote from chat")).toBeTruthy();
});

it("does not prefetch hidden message columns or inject primary-column source-message buttons", async () => {
  const table = multiLensTable();
  table.defaultView.view.hidden = ["fld_evidence"];
  const requestedFields: string[][] = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; rows?: string[]; fields?: string[] } }).body;
    if (body.aggregate) return ok({ kind: "aggregate", items: [{ total: 2 }], pagination: { has_more_before: false, has_more_after: false } });
    if (body.fields) requestedFields.push(body.fields);
    const items = sampleRows.slice(0, 2).map(row => ({
      ...row,
      values: Object.fromEntries(Object.entries(row.values).filter(([k]) => (body.fields ?? []).includes(k))),
    }));
    if (body.rows) {
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), refs: sampleRefs, items: items.map(row => ({ row })) });
    }
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      viewID: table.defaultView.view.id,
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      fields: fieldHeaders(table, body.fields ?? []),
      refs: sampleRefs,
      items,
      total: 2,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <TableCoreGrid node={gridNode} />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Ship Wave 2")).toBeTruthy();
  expect(screen.queryByRole("columnheader", { name: "Evidence" })).toBeNull();
  expect(requestedFields.some(fields => fields.includes("fld_evidence"))).toBe(false);
  expect(document.querySelector("[data-open-evidence]")).toBeNull();
  expect(screen.getAllByRole("button", { name: wt("Open") }).length).toBeGreaterThanOrEqual(1);
});

it("renders Feishu two-row chrome with 0 StatsBar, 0 ColumnFooterSummary, 0 redundant stats requests, and slim record-count bar", async () => {
  const user = userEvent.setup();
  const table = multiLensTable();
  const statsCalls: unknown[] = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(structuredClone(table));
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(structuredClone(table.defaultView));
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; rows?: string[]; fields?: string[] } }).body;
    if (body.aggregate) {
      statsCalls.push(body.aggregate);
      return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
    }
    if (body.rows) {
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        refs: sampleRefs,
        items: sampleRows.filter(r => body.rows!.includes(r.rowID)).map(row => ({
          row: { ...row, values: Object.fromEntries(Object.entries(row.values).filter(([k]) => (body.fields ?? []).includes(k))) },
        })),
      });
    }
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      viewID: "view_table",
      viewETag: "v_table_1",
      queryRev: "v_table_q1",
      fields: fieldHeaders(table, body.fields ?? []),
      refs: sampleRefs,
      items: sampleRows.map(row => ({ ...row, values: {} })),
      total: sampleRows.length,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={cache}>
      <TableCoreGrid node={gridNode} />
    </QueryClientProvider>,
  );

  await screen.findByText("Ship Wave 2");

  expect(container.querySelector("[data-stats-bar]")).toBeNull();
  expect(screen.queryByTestId("column-footer-summary")).toBeNull();
  expect(statsCalls).toHaveLength(0);

  expect(container.querySelector("[data-view-tabs-bar]")).toBeTruthy();
  expect(container.querySelector("[data-view-toolbar]")).toBeTruthy();

  const statusBar = container.querySelector("[data-table-status-bar]");
  expect(statusBar?.textContent).toContain("3");

  const tabMenuTrigger = container.querySelector("[data-view-tab-menu-trigger]") as HTMLElement;
  expect(tabMenuTrigger).toBeTruthy();
  await user.click(tabMenuTrigger);
  const popover = within(await screen.findByRole("dialog", { name: wt("ViewSettings") }));
  expect(popover.getByRole("textbox", { name: wt("ViewName") })).toBeTruthy();
  expect(popover.getByRole("group", { name: wt("ViewLayout") })).toBeTruthy();
  expect(popover.getByRole("button", { name: wt("DuplicateView") })).toBeTruthy();
  await user.keyboard("{Escape}");

  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  const searchInput = screen.getByRole("textbox", { name: wt("SearchTable") });
  expect(searchInput).toBeTruthy();
  fireEvent.blur(searchInput);
  await waitFor(() => expect(screen.queryByRole("textbox", { name: wt("SearchTable") })).toBeNull());
  expect(screen.getByRole("button", { name: wt("SearchTable") })).toBeTruthy();
});

it("supports in-place layout switch from tab menu, resets transients, and disables switch while unsaved draft exists", async () => {
  const user = userEvent.setup();
  const table = multiLensTable();
  const patchCalls: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(structuredClone(table));
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(structuredClone(table.defaultView));
    throw new Error(`Unexpected GET ${path}`);
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: Record<string, unknown> }).body;
    patchCalls.push(body);
    if (typeof body.layout === "string") {
      table.defaultView = {
        ...table.defaultView,
        viewETag: "v_table_2",
        queryRev: "v_table_q2",
        view: {
          ...table.defaultView.view,
          layout: body.layout as "table" | "board" | "timeline" | "calendar" | "gantt" | "plugin",
        },
      };
      table.views = table.views.map(v => v.id === table.defaultView.view.id ? { ...v, viewETag: "v_table_2", queryRev: "v_table_q2" } : v);
    }
    return ok({
      status: "committed",
      committed: true,
      requestID: body.requestID,
      items: [{ action: "updateView", status: "applied", nodeID: table.id, viewID: table.defaultView.view.id, viewETag: "v_table_2" }],
    });
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { rows?: string[]; fields?: string[] } }).body;
    if (body.rows) {
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        refs: sampleRefs,
        items: sampleRows.map(row => ({ row })),
      });
    }
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      viewID: "view_table",
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      fields: fieldHeaders(table, body.fields ?? []),
      refs: sampleRefs,
      items: sampleRows.map(row => ({ ...row, values: {} })),
      total: sampleRows.length,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={cache}>
      <TableCoreGrid node={gridNode} />
    </QueryClientProvider>,
  );

  await screen.findByText("Ship Wave 2");

  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  await user.type(screen.getByRole("textbox", { name: wt("SearchTable") }), "Ship");
  await new Promise(resolve => setTimeout(resolve, 250));

  const firstCell = screen.getByRole("gridcell", { name: "Title · r1" });
  await user.dblClick(firstCell);
  const editor = await screen.findByRole("textbox", { name: "Title" });
  await user.type(editor, " draft");

  const tabMenuTrigger = container.querySelector("[data-view-tab-menu-trigger]") as HTMLElement;
  await user.click(tabMenuTrigger);
  const blockedPopover = within(await screen.findByRole("dialog", { name: wt("ViewSettings") }));
  const timelineWhileEditing = blockedPopover.getByRole("button", { name: wt("LayoutTimeline") });
  expect(timelineWhileEditing.hasAttribute("disabled")).toBe(true);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("ViewSettings") })).toBeNull());

  const currentEditor = screen.getByRole("textbox", { name: "Title" });
  await user.click(currentEditor);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Title" })).toBeNull());

  await user.click(tabMenuTrigger);
  const popover = within(await screen.findByRole("dialog", { name: wt("ViewSettings") }));
  await user.click(popover.getByRole("button", { name: wt("LayoutTimeline") }));

  await waitFor(() => expect(patchCalls.some(p => p.layout === "timeline")).toBe(true));
  await waitFor(() => expect(screen.queryByRole("textbox", { name: wt("SearchTable") })).toBeNull());
  const nonTableStatusBar = container.querySelector("[data-table-status-bar]");
  expect(nonTableStatusBar).not.toBeNull();
  expect(nonTableStatusBar!.className).not.toContain("hidden");
  await waitFor(() => expect(nonTableStatusBar!.textContent).toContain("3"));
});
