import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client, type Schemas } from "@/lib/api";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import type { Row, Table } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { shellText, tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, rowField } from "@/test/row-fixtures";
import { TableCoreGrid } from "./grid";
import {
  buildTableSearchFilter,
  collectSearchMatches,
  computeScrollTargetForCell,
  getSearchHighlightRanges,
  resolveTableSearch,
  tokenizeSearchQuery,
} from "./search-matches";

type TableFilter = Schemas["http.TableFilterInput"];

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

function evaluateServerFilter(row: Row, filter: TableFilter | undefined): boolean {
  if (!filter) return true;
  if ("op" in filter && filter.op === "or" && Array.isArray(filter.args)) {
    return filter.args.some(arg => evaluateServerFilter(row, arg));
  }
  if ("op" in filter && filter.op === "and" && Array.isArray(filter.args)) {
    return filter.args.every(arg => evaluateServerFilter(row, arg));
  }
  if (!("field" in filter) || typeof filter.field !== "string") return false;
  const val = row.values[filter.field];
  if (filter.op === "contains" && typeof filter.value === "string") {
    return typeof val === "string" && val.includes(filter.value);
  }
  if (filter.op === "text.search" && typeof filter.value === "string") {
    if (typeof val !== "string") return false;
    const lower = val.toLocaleLowerCase();
    const tokens = tokenizeSearchQuery(filter.value);
    return tokens.length > 0 && tokens.every(token => lower.includes(token));
  }
  if (filter.op === "in" && Array.isArray(filter.values)) {
    return typeof val === "string" && filter.values.includes(val);
  }
  if (filter.op === "hasAny" && Array.isArray(filter.values)) {
    return Array.isArray(val) && val.some(item => typeof item === "string" && filter.values!.includes(item));
  }
  if (filter.op === "eq") {
    return val === filter.value;
  }
  return false;
}

function wideSearchTable(options?: { enableVisibleFullText?: boolean }): { table: Table; rows: Row[]; refs: WorkspaceRefs } {
  const enableVisibleFullText = options?.enableVisibleFullText ?? false;
  const fields: Table["fields"] = [
    {
      ...rowField("name", "Name", "text"),
      operators: enableVisibleFullText ? ["text.search", "contains"] : ["contains"],
      fullTextEligible: enableVisibleFullText,
      fullTextSelected: enableVisibleFullText,
    },
    { ...rowField("col2", "Summary", "text"), operators: ["contains"] },
    { ...rowField("col3", "Notes", "text"), operators: ["contains"] },
    { ...rowField("col4", "Region", "text"), operators: ["contains"] },
    { ...rowField("col5", "Department", "text"), operators: ["contains"] },
    { ...rowField("col6", "Website", "url"), operators: ["contains"] },
    {
      ...rowField("col7", "Status", "select"),
      config: { options: [{ id: "opt_a", name: "Apollo Ready", color: "blue" }] },
      operators: ["in"],
    },
    {
      ...rowField("col7b", "Tags", "multiSelect"),
      config: { options: [{ id: "tag_a", name: "Apollo Tag", color: "green" }] },
      operators: ["hasAny"],
    },
    { ...rowField("col8", "Owner", "identity"), config: { multiple: true }, operators: [] },
    { ...rowField("col9", "Project", "relation"), config: { table: "t_proj", multiple: true }, operators: [] },
    { ...rowField("col10", "Doc", "file"), operators: [] },
    { ...rowField("col11", "Amount", "number"), operators: ["eq"] },
    { ...rowField("col12", "Due", "date"), operators: ["eq"] },
    { ...rowField("hidden_fts", "Hidden Secret", "text"), operators: ["text.search", "contains"], fullTextEligible: true, fullTextSelected: true },
  ];
  const table: Table = {
    id: "tbl_search",
    path: "/Search.data",
    name: "SearchTableTest",
    primary: "name",
    definitionETag: "ds_1",
    tableETag: "ts_1",
    indexes: [],
    fullText: enableVisibleFullText ? ["name", "hidden_fts"] : ["hidden_fts"],
    fields,
    views: [{ id: "v_main", name: "All", status: "ready", viewETag: "ve_1", queryRev: "qr_1", isDefault: true }],
    defaultView: {
      isDefault: true,
      status: "ready",
      issues: [],
      viewETag: "ve_1",
      queryRev: "qr_1",
      view: {
        id: "v_main",
        name: "All",
        layout: "table",
        fieldOrder: fields.map(f => f.id),
        hidden: ["hidden_fts"],
        widths: Object.fromEntries(fields.map(f => [f.id, 200])),
        sort: [],
      },
    },
  };
  const rows: Row[] = [
    {
      rowID: "r1",
      etag: "e1",
      values: {
        name: "Apollo Launch Checklist",
        col2: "General overview",
        col3: "No match here",
        col4: "North",
        col5: "Engineering",
        col6: "https://Apollo.example.test",
        col7: "opt_a",
        col7b: ["tag_a"],
        col8: ["id_alice"],
        col9: ["proj_1"],
        col10: "doc_1",
        col11: 4200,
        col12: "2026-12-20",
        hidden_fts: "TopSecretHiddenOnly",
      },
    },
    {
      rowID: "r2",
      etag: "e2",
      values: {
        name: "Gemini Mission",
        col2: "Apollo Backup Plan",
        col3: "apollo lowercase note",
        col4: "South",
        col5: "Operations",
        col6: "https://gemini.example.test",
        col7: undefined,
        col7b: [],
        col8: ["id_apollo"],
        col9: [],
        col10: undefined,
        col11: 99,
        col12: "2026-11-01",
        hidden_fts: "OtherHidden",
      },
    },
  ];
  const refs: WorkspaceRefs = {
    identities: {
      id_alice: { name: "Alice Chen", channelID: "c1", kind: "person", sourceID: "u1" },
      id_apollo: { name: "Apollo Team", channelID: "c1", kind: "group", sourceID: "g1" },
    },
    rows: {
      proj_1: { tableID: "t_proj", title: "Apollo Core" },
    },
    files: {
      doc_1: { path: "/Specs/Apollo-Design.md", kind: "document" },
    },
  };
  return { table, rows, refs };
}

beforeEach(() => {
  chooseLocale("en");
  window.localStorage.clear();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  chooseLocale("");
});

describe("Unified table search scope and 1/N cross-axis navigation", () => {
  it("prioritizes visible full-text fields exclusively (no OR with contains/in/eq) to preserve 100k FTS index speed", () => {
    const { table, rows } = wideSearchTable({ enableVisibleFullText: true });
    const visible = table.fields.filter(field => !table.defaultView.view.hidden.includes(field.id));
    const hydrated = new Map(rows.map(r => [r.rowID, r]));

    const ftsFilter = buildTableSearchFilter(visible, "Apollo");
    expect(ftsFilter).toEqual({ field: "name", op: "text.search", value: "Apollo" });
    expect(JSON.stringify(ftsFilter)).not.toContain("contains");
    expect(JSON.stringify(ftsFilter)).not.toContain("hidden_fts");

    const ftsNumFilter = buildTableSearchFilter(visible, "4200");
    expect(ftsNumFilter).toEqual({ field: "name", op: "text.search", value: "4200" });

    expect(collectSearchMatches(rows, hydrated, visible, "Apollo").map(m => `${m.rowID}:${m.fieldID}`)).toEqual(["r1:name"]);
    expect(collectSearchMatches(rows, hydrated, visible, "apollo checklist").map(m => `${m.rowID}:${m.fieldID}`)).toEqual(["r1:name"]);
  });

  it("combines visible contains, options, and numeric eq when no visible full-text column exists and enforces case-sensitive contains", () => {
    const { table, rows } = wideSearchTable({ enableVisibleFullText: false });
    const visible = table.fields.filter(field => !table.defaultView.view.hidden.includes(field.id));
    const hydrated = new Map(rows.map(r => [r.rowID, r]));

    const textFilter = buildTableSearchFilter(visible, "Apollo");
    expect(textFilter).toEqual({
      op: "or",
      args: [
        { field: "name", op: "contains", value: "Apollo" },
        { field: "col2", op: "contains", value: "Apollo" },
        { field: "col3", op: "contains", value: "Apollo" },
        { field: "col4", op: "contains", value: "Apollo" },
        { field: "col5", op: "contains", value: "Apollo" },
        { field: "col6", op: "contains", value: "Apollo" },
        { field: "col7", op: "in", values: ["opt_a"] },
        { field: "col7b", op: "hasAny", values: ["tag_a"] },
      ],
    });
    expect(JSON.stringify(textFilter)).not.toContain("hidden_fts");

    const matches = collectSearchMatches(rows, hydrated, visible, "Apollo");
    expect(matches.map(m => `${m.rowID}:${m.fieldID}`)).toEqual([
      "r1:name",
      "r1:col6",
      "r1:col7",
      "r1:col7b",
      "r2:col2",
    ]);

    expect(getSearchHighlightRanges("apollo lowercase note", "Apollo", false)).toEqual([]);
    expect(getSearchHighlightRanges("Apollo Backup Plan", "Apollo", false)).toEqual([[0, 6]]);

    const numFilter = buildTableSearchFilter(visible, "4200");
    expect(numFilter).toEqual({
      op: "or",
      args: [
        { field: "name", op: "contains", value: "4200" },
        { field: "col2", op: "contains", value: "4200" },
        { field: "col3", op: "contains", value: "4200" },
        { field: "col4", op: "contains", value: "4200" },
        { field: "col5", op: "contains", value: "4200" },
        { field: "col6", op: "contains", value: "4200" },
        { field: "col11", op: "eq", value: 4200 },
      ],
    });
    expect(collectSearchMatches(rows, hydrated, visible, "4200").map(m => `${m.rowID}:${m.fieldID}`)).toEqual(["r1:col11"]);

    expect(collectSearchMatches(rows, hydrated, visible, "2026-12-20")).toEqual([]);
    expect(collectSearchMatches(rows, hydrated, visible, "Alice Chen")).toEqual([]);
  });

  it("tokenizes mixed CJK/Latin/digit queries and supports single-CJK character fallback for full-text columns", () => {
    expect(tokenizeSearchQuery("南京API")).toEqual(["南京", "api"]);
    expect(tokenizeSearchQuery("Q3总结/复盘")).toEqual(["q3", "总结", "复盘"]);
    expect(tokenizeSearchQuery("API南京2026")).toEqual(["api", "南京", "2026"]);

    const ftsField = {
      ...rowField("notes", "Notes", "text"),
      operators: ["text.search", "contains"],
      fullTextEligible: true,
      fullTextSelected: true,
    };
    const rowMixed: Row = {
      rowID: "r_cn",
      etag: "e_cn",
      values: { notes: "需要南京报价，API方案稍后补充" },
    };
    const rowSplitCjk: Row = {
      rowID: "r_c1",
      etag: "e_c1",
      values: { notes: "顺与逆不可兼得" },
    };
    const hydrated = new Map([
      [rowMixed.rowID, rowMixed],
      [rowSplitCjk.rowID, rowSplitCjk],
    ]);

    expect(collectSearchMatches([rowMixed], hydrated, [ftsField], "南京API")).toEqual([
      { rowIndex: 0, colIndex: 0, rowID: "r_cn", fieldID: "notes" },
    ]);
    expect(collectSearchMatches([rowMixed], hydrated, [ftsField], "API 南京")).toEqual([
      { rowIndex: 0, colIndex: 0, rowID: "r_cn", fieldID: "notes" },
    ]);
    expect(collectSearchMatches([rowSplitCjk], hydrated, [ftsField], "不可逆")).toEqual([
      { rowIndex: 0, colIndex: 0, rowID: "r_c1", fieldID: "notes" },
    ]);

    const ranges = getSearchHighlightRanges("需要南京报价，API方案稍后补充", "南京API", true);
    expect(ranges.map(([s, e]) => "需要南京报价，API方案稍后补充".slice(s, e))).toEqual(["南京", "API"]);

    const reversedRanges = getSearchHighlightRanges("需要南京报价，API方案稍后补充", "API 南京", true);
    expect(reversedRanges.map(([s, e]) => "需要南京报价，API方案稍后补充".slice(s, e))).toEqual(["南京", "API"]);

    const fallbackRanges = getSearchHighlightRanges("顺与逆不可兼得", "不可逆", true);
    expect(fallbackRanges.map(([s, e]) => "顺与逆不可兼得".slice(s, e))).toEqual(["逆不可"]);

    const separatedFallbackRanges = getSearchHighlightRanges("顺与逆，不可兼得", "不可逆", true);
    expect(separatedFallbackRanges.map(([s, e]) => "顺与逆，不可兼得".slice(s, e))).toEqual(["逆", "不可"]);
  });

  it("never produces an empty or filter when no visible column is searchable and avoids 400 requests in TableGrid", async () => {
    const user = userEvent.setup();
    const fields: Table["fields"] = [
      { ...rowField("due", "Due", "date"), operators: ["eq"] },
      { ...rowField("done", "Done", "checkbox"), operators: ["eq"] },
      { ...rowField("amount", "Amount", "number"), operators: ["eq"] },
    ];
    const resolved = resolveTableSearch(fields, "not-a-number");
    expect(resolved.hasSearchableFields).toBe(false);
    expect(resolved.filter).toBeUndefined();
    expect(buildTableSearchFilter(fields, "not-a-number")).toBeUndefined();

    const table: Table = {
      id: "tbl_no_search",
      path: "/DatesOnly.data",
      name: "DatesOnly",
      primary: null,
      definitionETag: "dn_1",
      tableETag: "tn_1",
      indexes: [],
      fullText: [],
      fields,
      views: [{ id: "v_main", name: "All", status: "ready", viewETag: "ve_1", queryRev: "qr_1", isDefault: true }],
      defaultView: {
        isDefault: true,
        status: "ready",
        issues: [],
        viewETag: "ve_1",
        queryRev: "qr_1",
        view: {
          id: "v_main",
          name: "All",
          layout: "table",
          fieldOrder: ["due", "done", "amount"],
          hidden: [],
          widths: {},
          sort: [],
        },
      },
    };
    const rows: Row[] = [{ rowID: "r1", etag: "e1", values: { due: "2026-12-20", done: true, amount: 10 } }];
    const sentFilters: Array<TableFilter | undefined> = [];

    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/workspace/tables/{id}") return ok(structuredClone(table));
      throw new Error(`Unexpected GET ${path}`);
    });
    vi.spyOn(client, "POST").mockImplementation(async (_path: string, req) => {
      const body = (req as { body: { rows?: string[]; fields?: string[]; filter?: TableFilter } }).body;
      const requested = body.fields ?? [];
      if (Array.isArray(body.rows)) {
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, requested),
          items: rows.map(row => ({ row })),
        });
      }
      sentFilters.push(body.filter);
      return ok({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        viewID: "v_main",
        viewETag: "ve_1",
        queryRev: "qr_1",
        fields: fieldHeaders(table, requested),
        items: rows,
        total: rows.length,
        pagination: { has_more_before: false, has_more_after: false },
      });
    });

    const node = { ...gridNode, id: table.id, name: table.name, path: table.path };
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={node} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await screen.findByRole("grid");
    const callsBeforeSearch = sentFilters.length;
    await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
    await user.type(screen.getByRole("textbox", { name: wt("SearchTable") }), "hello");

    await waitFor(() => expect(screen.getByTestId("search-match-count").textContent).toBe("0 / 0"));
    expect(sentFilters).toHaveLength(callsBeforeSearch);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByText(wt("NoMatches"))).toBeTruthy();
  });

  it("scrolls the far-right column completely inside [frozenRight, viewportWidth] without right-edge cropping", () => {
    const target = computeScrollTargetForCell({
      colIndex: 9,
      frozenCount: 1,
      colLeft: 2215,
      colWidth: 280,
      frozenRight: 300,
      rowTop: 102,
      rowHeight: 34,
      headerHeight: 34,
      currentScrollLeft: 0,
      currentScrollTop: 0,
      viewportWidth: 990,
      viewportHeight: 600,
      maxScrollLeft: 1635,
      maxScrollTop: 169,
    });
    const cellLeft = 2215 - target.left;
    const cellRight = 2215 + 280 - target.left;
    expect(cellLeft).toBeGreaterThanOrEqual(300);
    expect(cellRight).toBeLessThanOrEqual(990);

    const wideTarget = computeScrollTargetForCell({
      colIndex: 5,
      frozenCount: 1,
      colLeft: 1200,
      colWidth: 800,
      frozenRight: 300,
      rowTop: 34,
      rowHeight: 34,
      headerHeight: 34,
      currentScrollLeft: 0,
      currentScrollTop: 0,
      viewportWidth: 990,
      viewportHeight: 600,
      maxScrollLeft: 1635,
      maxScrollTop: 169,
    });
    expect(wideTarget.left).toBe(900);
  });

  it("keeps real TableGrid query filtering, 1/N counts, horizontal scroll, cached query reset, and hidden-column exclusion aligned", async () => {
    const user = userEvent.setup();
    const { table, rows, refs } = wideSearchTable({ enableVisibleFullText: false });
    const sentFilters: Array<TableFilter | undefined> = [];

    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/workspace/tables/{id}") return ok(structuredClone(table));
      throw new Error(`Unexpected GET ${path}`);
    });
    vi.spyOn(client, "POST").mockImplementation(async (_path: string, req) => {
      const body = (req as { body: { rows?: string[]; fields?: string[]; filter?: TableFilter } }).body;
      const requested = body.fields ?? [];
      if (Array.isArray(body.rows)) {
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, requested),
          refs,
          items: rows.filter(r => body.rows!.includes(r.rowID)).map(row => ({
            row: {
              ...row,
              values: Object.fromEntries(Object.entries(row.values).filter(([key]) => requested.includes(key))),
            },
          })),
        });
      }
      sentFilters.push(body.filter);
      const matched = rows.filter(row => evaluateServerFilter(row, body.filter));
      return ok({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        viewID: "v_main",
        viewETag: "ve_1",
        queryRev: "qr_1",
        fields: fieldHeaders(table, requested),
        refs,
        items: matched.map(row => ({
          ...row,
          values: Object.fromEntries(Object.entries(row.values).filter(([key]) => requested.includes(key))),
        })),
        total: matched.length,
        pagination: { has_more_before: false, has_more_after: false },
      });
    });

    const node = { ...gridNode, id: table.id, name: table.name, path: table.path };
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={node} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await screen.findByText("Apollo Launch Checklist");
    const grid = screen.getByRole("grid");
    const scroller = grid.parentElement!;
    Object.defineProperty(scroller, "clientWidth", { value: 600, configurable: true });
    Object.defineProperty(scroller, "clientHeight", { value: 300, configurable: true });
    Object.defineProperty(scroller, "scrollWidth", { value: 2700, configurable: true });
    Object.defineProperty(scroller, "scrollHeight", { value: 600, configurable: true });

    await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
    const searchInput = screen.getByRole("textbox", { name: wt("SearchTable") });
    await user.type(searchInput, "Apollo");

    const counter = await screen.findByTestId("search-match-count");
    await waitFor(() => expect(counter.textContent).toBe("1 / 5"));
    expect(document.getElementById("table-cell-r1-name")?.getAttribute("data-search-match")).toBe("active");
    expect(document.getElementById("table-cell-r1-col6")?.getAttribute("data-search-match")).toBe("match");
    expect(document.getElementById("table-cell-r2-col2")?.getAttribute("data-search-match")).toBe("match");

    await user.keyboard("{Enter}");
    expect(counter.textContent).toBe("2 / 5");
    expect(document.getElementById("table-cell-r1-col6")?.getAttribute("data-search-match")).toBe("active");
    expect(scroller.scrollLeft).toBeGreaterThan(0);

    scroller.scrollLeft = 0;
    await user.clear(searchInput);
    await user.type(searchInput, "Gemini");
    await waitFor(() => expect(screen.getByTestId("search-match-count").textContent).toBe("1 / 1"));
    scroller.scrollLeft = 0;
    await user.clear(searchInput);
    await user.type(searchInput, "Apollo");
    await waitFor(() => expect(screen.getByTestId("search-match-count").textContent).toBe("1 / 5"));
    expect(document.getElementById("table-cell-r1-name")?.getAttribute("data-search-match")).toBe("active");
    expect(scroller.scrollLeft).toBe(0);

    await user.click(screen.getByRole("button", { name: wt("PreviousMatch") }));
    expect(screen.getByTestId("search-match-count").textContent).toBe("5 / 5");
    expect(document.getElementById("table-cell-r2-col2")?.getAttribute("data-search-match")).toBe("active");

    await user.click(screen.getByRole("button", { name: wt("NextMatch") }));
    expect(screen.getByTestId("search-match-count").textContent).toBe("1 / 5");

    await user.clear(searchInput);
    await user.type(searchInput, "4200");
    await waitFor(() => expect(screen.getByTestId("search-match-count").textContent).toBe("1 / 1"));
    expect(document.getElementById("table-cell-r1-col11")?.getAttribute("data-search-match")).toBe("active");
    expect(JSON.stringify(sentFilters.at(-1))).toContain('"op":"eq"');
    const col11Left = 40 + 11 * 200 - scroller.scrollLeft;
    const col11Right = col11Left + 200;
    expect(col11Left).toBeGreaterThanOrEqual(240);
    expect(col11Right).toBeLessThanOrEqual(600);

    await user.clear(searchInput);
    await user.type(searchInput, "TopSecretHiddenOnly");
    await waitFor(() => expect(screen.getByTestId("search-match-count").textContent).toBe("0 / 0"));
    expect(JSON.stringify(sentFilters.at(-1))).not.toContain("hidden_fts");
    expect(screen.queryByText("Apollo Launch Checklist")).toBeNull();
    expect((screen.getByRole("button", { name: wt("PreviousMatch") }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: wt("NextMatch") }) as HTMLButtonElement).disabled).toBe(true);

    await user.clear(searchInput);
    await user.type(searchInput, "2026-12-20");
    await waitFor(() => expect(screen.getByTestId("search-match-count").textContent).toBe("0 / 0"));
    expect(screen.queryByText("Apollo Launch Checklist")).toBeNull();

    await user.click(screen.getByRole("button", { name: shellText("ClearSearch") }));
    expect(screen.queryByTestId("search-match-count")).toBeNull();
    expect(document.querySelectorAll("[data-search-match]")).toHaveLength(0);
  });

  it("suppresses misleading 0 / 0 counter when rows are present without hydrated matches", async () => {
    const user = userEvent.setup();
    const { table, rows, refs } = wideSearchTable({ enableVisibleFullText: false });
    let releaseHydration!: () => void;
    const hydrationGate = new Promise<void>(resolve => { releaseHydration = resolve; });

    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/workspace/tables/{id}") return ok(structuredClone(table));
      throw new Error(`Unexpected GET ${path}`);
    });
    vi.spyOn(client, "POST").mockImplementation(async (_path: string, req) => {
      const body = (req as { body: { rows?: string[]; fields?: string[]; filter?: TableFilter } }).body;
      const requested = body.fields ?? [];
      if (Array.isArray(body.rows)) {
        await hydrationGate;
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, requested),
          refs,
          items: rows.filter(r => body.rows!.includes(r.rowID)).map(row => ({
            row: {
              ...row,
              values: Object.fromEntries(Object.entries(row.values).filter(([key]) => requested.includes(key))),
            },
          })),
        });
      }
      const matched = rows.filter(row => evaluateServerFilter(row, body.filter));
      return ok({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        viewID: "v_main",
        viewETag: "ve_1",
        queryRev: "qr_1",
        fields: fieldHeaders(table, requested),
        refs,
        items: matched.map(row => ({ rowID: row.rowID, etag: row.etag, values: {} })),
        total: matched.length,
        pagination: { has_more_before: false, has_more_after: false },
      });
    });

    const node = { ...gridNode, id: table.id, name: table.name, path: table.path };
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={node} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await screen.findByRole("grid");
    await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
    await user.type(screen.getByRole("textbox", { name: wt("SearchTable") }), "Apollo");

    await waitFor(() => expect(screen.getAllByRole("row").length).toBeGreaterThan(1));
    expect(screen.queryByTestId("search-match-count")).toBeNull();

    releaseHydration();
    await waitFor(() => expect(screen.getByTestId("search-match-count").textContent).toBe("1 / 5"));
  });
});
