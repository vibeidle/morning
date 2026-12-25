import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ApiError, client } from "@/lib/api";
import { errorsChinese, errorsEnglish, translateWorkspaceError } from "@/locales/errors";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt, wt as workspaceText } from "@/locales/workspace";
import { fieldHeaders, tableFixture, gridNode } from "@/test/row-fixtures";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import type { FieldInfo, Row, Table } from "@/lib/workspace-rows";
import type { Impact } from "@/lib/workspace-fields";
import { TableCoreGrid } from "./grid";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;
const okNode = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
const mockGet = () => vi.mocked(client.GET as (path: string, options: unknown) => Promise<never>);
const mockPost = () => vi.mocked(client.POST as (path: string, options: { body: unknown; headers?: unknown }) => Promise<never>);
const peopleTable = { ...tableFixture, id: "people", name: "People", fields: [tableFixture.fields[0], { ...tableFixture.fields[1], id: "team", name: "Team", kind: "text" }] };
const people = [
  { rowID: "row_firstabc", etag: "a", values: { name: "Ada", team: "Engineering" } },
  { rowID: "row_lin", etag: "l", values: { name: "林晓", team: "Design" } },
  { rowID: "row_otherxyz", etag: "b", values: { name: "Ada", team: "Research" } },
];
const projects = { id: "node_projects", path: "/Projects", kind: "directory" };
const handbook = { id: "node_handbook", path: "/Projects/Design handbook.md", kind: "document" };
function rowsReply(table: Table, body: { rows?: unknown; fields: string[] }) {
  if (Array.isArray(body.rows)) return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields), items: body.rows.filter((id): id is string => typeof id === "string").map(id => ({ row: { rowID: id, etag: `e-${id}`, values: Object.fromEntries(Object.entries({ name: "Dune", amount: 15, score: 0.5 }).filter(([field]) => body.fields.includes(field))) } })) });
  return ok({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: "default", viewETag: "dv1", queryRev: "dq1", fields: fieldHeaders(table, body.fields), items: [{ rowID: "r1", etag: "e1", values: {} }, { rowID: "r2", etag: "e2", values: {} }, { rowID: "r3", etag: "e3", values: {} }], total: 3, pagination: { has_more_before: false, has_more_after: false } });
}

function setup(initial: Row[] = [
  { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } },
  { rowID: "r2", etag: "e2", values: { name: "", amount: 3, score: 0.25 } },
  { rowID: "r3", etag: "e3", values: { name: "Later", amount: 1, score: 0.1 } },
], delayInsert = false, openRow?: (rowID: string) => void, configureTable?: (table: typeof tableFixture) => void, preview = false, initialRow?: string, pageSize = preview ? 10 : undefined, refs?: WorkspaceRefs) {
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ width: 800, height: 600, top: 0, left: 0, right: 800, bottom: 600, x: 0, y: 0, toJSON: () => ({}) });
  const table = structuredClone(tableFixture);
  table.defaultView.view.hidden = [];
  configureTable?.(table);
  const rows = [...initial];
  const writes: { preview?: boolean; force?: boolean; ifTableMatch?: string; createOptions?: boolean; widths?: Record<string, number>; fieldOrder?: string[]; hidden?: string[]; filter?: unknown; optionOps?: { op: string; id?: string; name?: string; color?: string; before?: string | null }[]; updates?: { row: string; set?: Record<string, unknown>; expect?: Record<string, unknown> }[] }[] = [];
  const requestKeys: string[] = [];
  const receiptLookups: string[] = [];
  let releaseInsert = () => {};
  let insertStarted = false;
  let nextError: unknown;
  let nextReceipt: unknown;
  const fieldAdds: { name: string; kind: string }[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    const params = (options as { params?: { path?: { id: string }; query?: { path?: string; nodeID?: string } } })?.params;
    if (path === "/api/v1/workspace/writes/{requestID}") {
      const id = (options as { params?: { path?: { requestID?: string } } }).params?.path?.requestID ?? "";
      receiptLookups.push(id);
      return ok({ requestID: id, status: "committed", atomicity: "table", items: [] });
    }
    if (path === "/api/v1/workspace/files/list") return okNode(params?.query?.path === "/" ? [projects] : [handbook]);
    if (path === "/api/v1/workspace/files") return okNode(params?.query?.nodeID === handbook.id ? handbook : projects);
    return ok(params?.path?.id === "people" ? peopleTable : table);
  });
  const relationSearches: unknown[] = [];
  const tableQueries: { filter?: unknown; view?: string; includeCount?: boolean }[] = [];
  const deletions: { row: string; etag: string }[][] = [];
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { params, body } = JSON.parse(JSON.stringify(options)) as { params: { path: { id: string } }; body: { aggregate?: unknown[]; rows?: (string | Record<string, unknown>)[]; fields: string[]; after?: string; limit: number; cellOnly?: boolean; includeMeta?: boolean; includeCount?: boolean; position?: { after?: string }; filter?: { field?: string; op?: string; value?: string }; view?: string } };
    if (body.aggregate) {
      return ok({ kind: "aggregate", items: [{ total: rows.length }], pagination: { has_more_before: false, has_more_after: false } });
    }
    if (params?.path?.id === peopleTable.id) {
      if (body.filter?.value) relationSearches.push(body.filter);
      const items = people.filter(row => !body.filter || (body.filter.field === "name" && body.filter.op === "contains" && row.values.name.includes(body.filter.value ?? "")))
        .map(row => ({ ...row, values: Object.fromEntries(Object.entries(row.values).filter(([key]) => body.fields.includes(key))) }));
      return ok({ kind: "rows", tableID: peopleTable.id, definitionETag: peopleTable.definitionETag, fields: fieldHeaders(peopleTable, body.fields), items, pagination: { has_more_before: false, has_more_after: false } });
    }
    if (String(_path).endsWith("/rows/delete")) {
      const targets = body.rows as { row: string; etag: string }[];
      deletions.push(targets);
      if (targets.some(target => rows.find(row => row.rowID === target.row)?.etag !== target.etag)) return ok({ status: "failed", requestID: "delete-request", items: [], error: { code: "etag_conflict", message: "Observed row ETag differs" } });
      for (const target of targets) rows.splice(rows.findIndex(row => row.rowID === target.row), 1);
      return ok({ status: "committed", requestID: "delete-request", items: targets.map(target => ({ rowID: target.row, action: "delete", status: "applied" })) });
    }
    if ("field" in body) {
      const add = body as unknown as { field: { name: string; kind: string; config?: FieldInfo["config"] }; requestID: string };
      fieldAdds.push({ name: add.field.name, kind: add.field.kind });
      table.definitionETag = "d2";
      table.fields.push({ ...table.fields[0], id: "kickoff", name: add.field.name, kind: add.field.kind, config: add.field.config ?? {} });
      table.defaultView.view.fieldOrder.push("kickoff");
      table.defaultView.viewETag = "dv2";
      table.views[0].viewETag = "dv2";
      return ok({ status: "committed", committed: true, requestID: add.requestID, items: [{ nodeID: table.id, action: "add", status: "applied", fieldID: "kickoff", definitionETag: "d2" }] });
    }
    if (body.rows) {
      if (typeof body.rows[0] !== "string") {
        if (delayInsert) await new Promise<void>(resolve => { insertStarted = true; releaseInsert = resolve; });
        const row = { rowID: "r-new", etag: "en", values: body.rows[0] };
        const afterID = body.position?.after;
        const beforeID = (body.position as { before?: string } | undefined)?.before;
        const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : beforeID ? rows.findIndex(item => item.rowID === beforeID) : rows.length;
        rows.splice(at, 0, row);
        return ok({ status: "committed", items: [{ action: "insert", rowID: row.rowID }] });
      }
      expect(body.cellOnly).toBeUndefined();
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields), ...(refs ? { refs } : {}), items: body.rows.filter((id): id is string => typeof id === "string").map(id => {
        const { meta, ...row } = rows.find(row => row.rowID === id)!;
        return { row: { ...row, ...(body.includeMeta && { meta }), values: Object.fromEntries(Object.entries(row.values).filter(([field]) => body.fields.includes(field))) } };
      }) });
    }
    tableQueries.push({ filter: body.filter, view: body.view, includeCount: body.includeCount });
    const { filter, sort: [sort] } = table.defaultView.view;
    const matching = filter && "field" in filter ? rows.filter(row => {
      const value = row.values[filter.field];
      if (filter.op === "gt") return Number(value) > Number(filter.value);
      if (filter.op === "contains") return String(value ?? "").includes(String(filter.value));
      return true;
    }) : rows;
    const ordered = sort ? [...matching].sort((left, right) => (Number(left.values[sort.field] ?? 0) - Number(right.values[sort.field] ?? 0)) * (sort.desc ? -1 : 1)) : matching;
    const start = body.after ? ordered.findIndex(row => row.rowID === body.after) + 1 : 0;
    const pageRows = ordered.slice(start, start + body.limit).map(row => ({ rowID: row.rowID, etag: row.etag, values: Object.fromEntries(Object.entries(row.values).filter(([key]) => body.fields.includes(key))) }));
    const after = start + body.limit < ordered.length ? pageRows.at(-1)?.rowID : undefined;
    return ok({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: "default", viewETag: table.defaultView.viewETag, queryRev: table.defaultView.queryRev, fields: fieldHeaders(table, body.fields), ...(refs ? { refs } : {}), items: pageRows, total: ordered.length, pagination: { has_more_before: start > 0, has_more_after: !!after, after_cursor: after } });
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (path: string, options: unknown) => {
    requestKeys.push((options as { headers?: { "Idempotency-Key"?: string } }).headers?.["Idempotency-Key"] ?? "");
    const { body } = JSON.parse(JSON.stringify(options)) as { body: { requestID?: string; preview?: boolean; force?: boolean; ifTableMatch?: string; createOptions?: boolean; widths?: Record<string, number>; fieldOrder?: string[]; hidden?: string[]; sort?: Table["defaultView"]["view"]["sort"]; filter?: Table["defaultView"]["view"]["filter"]; optionOps?: { op: string; id?: string; name?: string; color?: string; before?: string | null }[]; updates?: { row: string; set?: Record<string, unknown>; unset?: string[]; expect?: Record<string, unknown> }[] } };
    writes.push(body);
    if (nextError) { const error = nextError; nextError = undefined; throw error; }
    if (nextReceipt) { const receipt = nextReceipt; nextReceipt = undefined; return ok(receipt); }
    if (path.includes("/views/")) {
      const queryChanged = Boolean(body.sort) || "filter" in body;
      Object.assign(table.defaultView.view, { ...(body.widths && { widths: body.widths }), ...(body.fieldOrder && { fieldOrder: body.fieldOrder }), ...(body.hidden && { hidden: body.hidden }), ...(body.sort && { sort: body.sort }), ...("filter" in body && { filter: body.filter }) });
      const nextRev = Number(table.defaultView.viewETag.replace(/\D+/g, "") || "1") + 1;
      table.defaultView.viewETag = `dv${nextRev}`;
      table.views[0].viewETag = `dv${nextRev}`;
      if (queryChanged) {
        const nextQueryRev = Number(table.defaultView.queryRev.replace(/\D+/g, "") || "1") + 1;
        table.defaultView.queryRev = `dq${nextQueryRev}`;
        table.views[0].queryRev = `dq${nextQueryRev}`;
      }
      return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, viewID: "default", action: "updateView", status: "applied", viewETag: table.defaultView.viewETag }] });
    }
    if (path.includes("/fields/")) {
      const field = table.fields.find(item => item.id === "status" || item.id === "priority" || item.id === "tags")!;
      if (body.preview) return ok({ kind: "preview", action: "removeOption", tableID: table.id, path: table.path, definitionETag: table.definitionETag, fieldID: field.id, tableETag: table.tableETag, requiresClear: true, counts: { rows: rows.length, missing: 0, null: 0, stored: rows.length, nonEmpty: rows.length, convertible: 0, unconvertible: 0, clearCount: rows.length, takeoverCount: 0, affectedRows: rows.length }, blockers: [], views: [], samples: [], indexes: [], fullText: [], newOptions: [], dependents: [] });
      for (const operation of body.optionOps ?? []) {
        if (operation.op === "patch") {
          const option = field.config.options!.find(item => item.id === operation.id)!;
          if (operation.name) option.name = operation.name;
          if (operation.color) option.color = operation.color;
        } else if (operation.op === "remove") {
          field.config.options = field.config.options!.filter(item => item.id !== operation.id);
          for (const row of rows) {
            if (Array.isArray(row.values[field.id])) row.values[field.id] = (row.values[field.id] as string[]).filter(id => id !== operation.id);
            else if (row.values[field.id] === operation.id) delete row.values[field.id];
          }
        } else if (operation.op === "move") {
          const options = field.config.options!;
          const option = options.find(item => item.id === operation.id)!;
          const rest = options.filter(item => item.id !== option.id);
          const before = operation.before ? rest.findIndex(item => item.id === operation.before) : -1;
          rest.splice(before < 0 ? rest.length : before, 0, option);
          field.config.options = rest;
        }
      }
      table.definitionETag = `d${Number(table.definitionETag.slice(1)) + 1}`;
      const action = body.optionOps?.some(operation => operation.op === "remove") ? "removeOption" : "configure";
      return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action, status: "applied", fieldID: field.id, definitionETag: table.definitionETag }] });
    }
    for (const update of body.updates ?? []) {
      const row = rows.find(item => item.rowID === update.row)!;
      for (const [fieldID, rawValue] of Object.entries(update.set ?? {})) {
        const field = table.fields.find(item => item.id === fieldID)!;
        if (body.createOptions && (field.kind === "select" || field.kind === "multiSelect")) {
          const values = Array.isArray(rawValue) ? rawValue : [rawValue];
          const ids = values.map(value => {
            if (typeof value !== "string") return value;
            let option = field.config.options?.find(item => item.id === value || item.name === value);
            if (!option) { option = { id: `opt_${value.toLowerCase().replaceAll(" ", "_")}`, name: value, color: "default" }; field.config.options = [...(field.config.options ?? []), option]; }
            return option.id;
          });
          row.values[fieldID] = field.kind === "multiSelect" ? ids : ids[0];
        } else row.values[fieldID] = rawValue;
      }
      for (const field of update.unset ?? []) delete row.values[field];
    }
    return ok({ status: "committed", items: (body.updates ?? []).map(update => ({ rowID: update.row, values: rows.find(row => row.rowID === update.row)?.values })) });
  });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000 } } });
  render(<QueryClientProvider client={cache}><TableCoreGrid node={gridNode} rowID={initialRow} openRow={openRow} preview={preview} pageSize={pageSize} /></QueryClientProvider>);
  return { rows, writes, requestKeys, receiptLookups, relationSearches, fieldAdds, deletions, table, tableQueries, cache, failNext: (error: unknown) => { nextError = error; }, returnNext: (receipt: unknown) => { nextReceipt = receipt; }, releaseInsert: () => releaseInsert(), insertStarted: () => insertStarted };
}

function holdNextPeekRead() {
  let release!: () => void;
  const barrier = new Promise<void>(resolve => { release = resolve; });
  let started = false;
  const post = vi.mocked(client.POST).getMockImplementation()!;
  vi.mocked(client.POST).mockImplementation(async (path, options) => {
    const response = (post as (path: string, options: unknown) => Promise<unknown>)(path, options);
    const { body } = options as { body: { rows?: string[]; includeMeta?: boolean } };
    if (!started && path === "/api/v1/workspace/tables/{id}/rows/query" && body.includeMeta && body.rows?.[0] === "r1") {
      started = true;
      await barrier;
    }
    return response;
  });
  return { release, started: () => started };
}

function changeImpact(table: ReturnType<typeof setup>["table"], clearCount: number, fieldID = "amount", action = "convertField"): Impact {
  return {
    kind: "preview", action, tableID: table.id, path: table.path, definitionETag: table.definitionETag, tableETag: table.tableETag,
    fieldID, requiresClear: clearCount > 0, blockers: [], views: [], indexes: [], fullText: [], dependents: [], newOptions: [],
    samples: clearCount ? [{ rowID: "r1", before: "about 3h", afterMissing: true }] : [],
    counts: { rows: 50, missing: 0, null: 0, stored: 50, nonEmpty: 50, convertible: 39, unconvertible: clearCount, clearCount, takeoverCount: 0, affectedRows: clearCount },
  };
}

beforeEach(() => chooseLocale("en"));
afterEach(() => { cleanup(); vi.useRealTimers(); vi.restoreAllMocks(); chooseLocale(""); });

const numberedRows = (count: number) => Array.from({ length: count }, (_, index) => ({ rowID: `order-${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}` } }));
const countLabel = (count: string) => count === "1" ? wt("RecordCountOne") : formatMessage(wt("RecordCount"), { count });
const loadedCountLabel = (loaded: string, total: string) => formatMessage(wt("RecordCountFiltered"), { loaded, total });

it.each([[501, "501"], [10_000, "10,000"]])("shows the server total of %i independently of the loaded first page", async (total, formatted) => {
  const { table } = setup([], false);
  let release!: () => void;
  const continuation = new Promise<void>(resolve => { release = resolve; });
  const rows = numberedRows(500);
  const reply = (body: { fields: string[]; rows?: string[]; after?: string }) => {
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields) };
    if (body.rows) return ok({ ...base, kind: "exact", items: rows.filter(row => body.rows!.includes(row.rowID)).map(row => ({ row })) });
    return ok({ ...base, kind: "rows", viewID: "default", viewETag: "dv1", queryRev: "dq1", total, items: body.after ? [] : rows.map(row => ({ ...row, values: {} })), pagination: { has_more_before: false, has_more_after: !body.after, after_cursor: body.after ? undefined : "next" } });
  };
  const requests: unknown[] = [];
  vi.mocked(client.POST).mockImplementation(async (_path: string, options: { body: Parameters<typeof reply>[0] & { includeCount?: boolean; aggregate?: unknown[] } }) => {
    const body = options.body;
    if (body.aggregate) return ok({ kind: "aggregate", items: [{ total }], pagination: { has_more_before: false, has_more_after: false } });
    if (!body.rows) requests.push(body.includeCount);
    if (body.after) await continuation;
    return reply(body);
  });
  await screen.findByText("Order 1");
  expect(screen.getByText(loadedCountLabel("500", formatted))).toBeTruthy();
  expect(requests[0]).toBe(true);
  await act(async () => { release(); });
});

it("updates the Chat preview loaded count after More without claiming just ten rows", async () => {
  const user = userEvent.setup();
  setup(numberedRows(21), false, undefined, undefined, true);
  await screen.findByText("Order 10");
  expect(screen.getByText(loadedCountLabel("10", "21"))).toBeTruthy();
  await user.click(screen.getByRole("button", { name: wt("More") }));
  await screen.findByText("Order 20");
  expect(screen.getByText(loadedCountLabel("20", "21"))).toBeTruthy();
  expect(screen.queryByText(loadedCountLabel("10", "21"))).toBeNull();
});

it.each(["first read", "later read", "403", "incompatible Exact", "oversize"].flatMap(scenario => (["en", "zh-Hans"] as const).map(locale => [scenario, locale] as const)))("withdraws data actions on %s in %s and recovers from the targeted read", async (scenario, locale) => {
  chooseLocale(locale);
  const user = userEvent.setup();
  const { cache, writes, deletions } = setup();
  const post = vi.mocked(client.POST).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  let fail = scenario === "first read";
  const calls: string[] = [];
  const diagnostic = scenario === "oversize" ? "Projection too large" : scenario === "403" ? "Forbidden" : scenario === "incompatible Exact" ? locale === "zh-Hans" ? "读取结果不一致，刷新后才能编辑。" : "The reads disagree. Refresh before editing." : "Rows temporarily unavailable";
  vi.mocked(client.POST).mockImplementation(async (path: string, options: { body: { rows?: string[]; fields: string[] } }) => {
    const exact = !!options.body.rows;
    const isReadPath = path.endsWith("/query") || path.endsWith("/window");
    if (isReadPath) calls.push(exact ? "exact" : "rows");
    if (fail && isReadPath && exact === (scenario === "incompatible Exact")) {
      if (exact) return ok({ kind: "exact", tableID: "orders", definitionETag: "wrong", fields: fieldHeaders(tableFixture, options.body.fields), items: [] });
      throw new ApiError(scenario === "403" ? 403 : scenario === "oversize" ? 413 : 503, diagnostic, "", scenario === "oversize" ? { code: "limit_exceeded", layer: "query", actual: 1024, limit: 512, unit: "bytes" } : undefined);
    }
    return post(path, options);
  });
  if (!fail) {
    await user.click(await screen.findByText("Dune"));
    await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
    fail = true;
    await act(() => cache.invalidateQueries({ queryKey: ["table-core", "orders"], predicate: query => scenario === "incompatible Exact" ? query.queryKey[3] === "values" : query.queryKey[4] === "skeleton" }));
  }
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain(diagnostic);
  expect(alert.textContent).toContain(locale === "zh-Hans" ? "无法载入行。" : "Couldn’t load rows.");
  if (scenario === "oversize") expect(alert.textContent).toContain("query: 1024 / 512 bytes");
  expect(screen.queryByText("Dune")).toBeNull();
  expect(screen.queryByRole("grid")).toBeNull();
  expect(screen.queryByRole("button", { name: wt("NewRow") })).toBeNull();
  expect(screen.queryByRole("button", { name: formatMessage(wt("DeleteRows"), { count: 2 }) })).toBeNull();
  const beforeRetry = calls.length;
  fail = false;
  await user.click(within(alert).getByRole("button", { name: wt("Retry") }));
  await screen.findByText("Dune");
  expect(calls[beforeRetry]).toBe(scenario === "incompatible Exact" ? "exact" : "rows");
  expect(screen.queryByRole("alert")).toBeNull();
  expect(writes).toEqual([]);
  expect(deletions).toEqual([]);
});

it.each(["transport", "stale", "stale then offline"])("recovers the requested Chat page depth after %s continuation", async scenario => {
  const user = userEvent.setup();
  const { table } = setup([], false, undefined, undefined, true);
  const cursors: (string | undefined)[] = [];
  let stale = false;
  let offline = true;
  const rows = numberedRows(21);
  vi.mocked(client.POST).mockImplementation(async (_path: string, options: { body: { fields: string[]; after?: string } }) => {
    const { after, fields } = options.body;
    cursors.push(after);
    if (after === "old" && scenario !== "transport") { stale = true; throw new ApiError(409, "Cursor expired", "", { code: "cursor_stale" }); }
    if (after && offline && scenario !== "stale") throw new TypeError("Continuation unavailable");
    return ok({ tableID: table.id, kind: "rows", definitionETag: table.definitionETag, viewID: "default", viewETag: "dv1", queryRev: "dq1", fields: fieldHeaders(table, fields), total: rows.length,
      items: rows.slice(after ? 10 : 0, after ? 20 : 10), pagination: { has_more_before: false, has_more_after: true, after_cursor: after ? "last" : stale ? "fresh" : "old" } });
  });
  await screen.findByText("Order 1");
  await user.click(screen.getByRole("button", { name: wt("More") }));
  if (scenario !== "stale") {
    const alert = await screen.findByText("Continuation unavailable", { exact: false });
    expect(screen.queryByText("Order 1")).toBeNull();
    offline = false;
    await user.click(within(alert.closest('[role="alert"]')!).getByRole("button", { name: wt("Retry") }));
  }
  await screen.findByText("Order 20");
  expect(screen.getByText("Order 1")).toBeTruthy();
  expect(cursors).toEqual(scenario === "transport" ? [undefined, "old", "old"] : scenario === "stale" ? [undefined, "old", undefined, "fresh"] : [undefined, "old", undefined, "fresh", undefined, "fresh"]);
});

it("diagnoses a broken view without running its predicate and lets the user switch back", async () => {
  const user = userEvent.setup();
  const { table, tableQueries, writes } = setup(undefined, false, undefined, definition => { definition.views[1].status = "needsRepair"; });
  const get = vi.mocked(client.GET).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  vi.mocked(client.GET).mockImplementation(async (path: string, options: unknown) => path.endsWith("/{vid}") ? ok({ ...table.defaultView, isDefault: false, status: "needsRepair", viewETag: "v1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up", filter: { field: "gone", op: "eq", value: "x" } }, issues: [{ lastName: "Retired status", fieldPath: "/filter", fieldID: "gone", reason: "unknown_field" }] }) : get(path, options));
  await screen.findByText("Dune");
  fireEvent.keyDown(screen.getByRole("tab", { name: "Follow-up" }), { key: "Enter" });
  expect((await screen.findByRole("alert")).textContent).toContain("Retired status");
  expect(screen.queryByText("Dune")).toBeNull();
  expect(screen.queryByRole("grid")).toBeNull();
  const tab = screen.getByRole("tab", { name: "Follow-up", selected: true });
  const panel = screen.getByRole("tabpanel", { name: "Follow-up" });
  expect(tab.getAttribute("aria-controls")).toBe(panel.id);
  expect(panel.getAttribute("aria-labelledby")).toBe(tab.id);
  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await screen.findByText("Dune");
  expect(tableQueries.every(query => query.view === "default")).toBe(true);
  expect(writes).toEqual([]);
});

it("searches with server-admitted text fields without writing the view", async () => {
  const user = userEvent.setup();
  const h = setup(undefined, false, undefined, table => {
    table.fields[0].operators = ["contains"];
  });
  expect((await screen.findByRole("tab", { name: "Orders" })).getAttribute("aria-selected")).toBe("true");
  expect(screen.queryByRole("heading", { name: "Orders" })).toBeNull();
  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  await user.type(screen.getByRole("textbox", { name: "Search this table" }), "Northwind");
  await waitFor(() => expect(h.tableQueries.some(query => query.filter)).toBe(true));
  const query = h.tableQueries.find(item => item.filter)!;
  expect(query.filter).toEqual({ field: "name", op: "contains", value: "Northwind" });
  expect(h.writes).toEqual([]);
  expect(h.table.defaultView.view.filter).toBeUndefined();
});

it("offers sort choices only when the server marks a field sortable", async () => {
  const user = userEvent.setup();
  setup(undefined, false, undefined, table => {
    table.fields.push({ ...table.fields[1], id: "tags", name: "Tags", kind: "multiSelect", sortable: false, config: { options: [{ id: "opt_a", name: "A", color: "default" }] } });
    table.defaultView.view.fieldOrder.push("tags");
  });
  await user.click(await screen.findByRole("button", { name: /Sort|排序/ }));
  const picker = within(screen.getByRole("dialog")).getByRole("combobox");
  expect(within(picker).queryByRole("option", { name: "Tags" })).toBeNull();
});

it("writes table settings by property ID and uses the refreshed full-text selection", async () => {
  const user = userEvent.setup();
  const { table, tableQueries } = setup(undefined, false, undefined, definition => {
    definition.fields[0].fullTextEligible = true;
    definition.fields[0].operators = ["text.search"];
    definition.fields[1].orderedIndex = true;
  });
  const settings = vi.mocked(client.PATCH as (path: string, options: { body: { name: string; primary: string | null; indexes: Table["indexes"]; fullText?: string[]; requestID: string } }) => Promise<never>);
  settings.mockImplementation(async (_path, { body }) => {
    Object.assign(table, { name: body.name, primary: body.primary, indexes: body.indexes, fullText: body.fullText ?? table.fullText, definitionETag: "d2" });
    table.fields[0].fullTextSelected = table.fullText.includes("name");
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, status: "applied", action: "tableSettings", definitionETag: "d2" }] });
  });
  await screen.findByText("Dune");
  await user.click(screen.getByRole("button", { name: wt("TableSettings") }));
  const dialog = within(await screen.findByRole("dialog"));
  await user.clear(dialog.getByRole("textbox", { name: workspaceText("Name") }));
  await user.type(dialog.getByRole("textbox", { name: workspaceText("Name") }), "Shipments");
  await user.selectOptions(dialog.getByRole("combobox", { name: workspaceText("Primary") }), "");
  await user.click(dialog.getByRole("tab", { name: workspaceText("SettingsTabAdvanced") }));
  await user.click(dialog.getByRole("checkbox", { name: `${workspaceText("FullText")} Name` }));
  const indexes = within(dialog.getByRole("group", { name: workspaceText("Indexes") }));
  await user.click(indexes.getByRole("button", { name: workspaceText("Add") }));
  await user.type(indexes.getByRole("textbox", { name: workspaceText("Name") }), "by amount");
  await user.selectOptions(indexes.getByRole("combobox", { name: workspaceText("Fields") }), "amount");
  await user.click(dialog.getByRole("button", { name: workspaceText("Save") }));
  await screen.findByRole("grid", { name: "Shipments" });
  expect(settings.mock.calls).toEqual([["/api/v1/workspace/tables/{id}", expect.objectContaining({ body: {
    name: "Shipments", primary: null, fullText: ["name"], indexes: [{ name: "by amount", fields: ["amount"] }], ifDefinitionETag: "d1", requestID: expect.any(String),
  } })]]);
  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  await user.type(screen.getByRole("textbox", { name: wt("SearchTable") }), "Dune");
  await waitFor(() => expect(tableQueries.at(-1)?.filter).toEqual({ field: "name", op: "text.search", value: "Dune" }));
  expect(settings).toHaveBeenCalledTimes(1);
});

function withOptions(table: typeof tableFixture) {
  const options = (id: string, name: string, color = "default") => ({ id, name, color });
  table.fields = [
    table.fields[0],
    { ...table.fields[1], id: "status", name: "Status", kind: "select", config: { options: [options("opt_pilot", "Pilot", "blue"), options("opt_enterprise", "Enterprise", "purple"), options("opt_priority", "Priority", "blue")] } },
    { ...table.fields[2], id: "tags", name: "Tags", kind: "multiSelect", config: { options: [options("opt_pilot", "Pilot", "blue"), options("opt_enterprise", "Enterprise", "purple")] } },
  ];
  table.defaultView.view.fieldOrder = ["name", "status", "tags"];
  table.defaultView.view.hidden = [];
  table.views[0].viewETag = table.defaultView.viewETag;
}

function withKinds(table: typeof tableFixture) {
  const field = (id: string, name: string, kind: string, config = {}, writable = true) => ({ ...table.fields[1], id, name, kind, config, writable });
  table.fields = [table.fields[0], field("due", "Due", "date"), field("assignee", "Assignee", "relation", { table: "people" }),
    field("done", "Done", "checkbox"), field("brief", "Brief", "file"), field("updated", "Updated", "updatedAt", {}, false),
    field("site", "Website", "url"), field("meeting", "Meeting", "date", { withTime: true, timezone: "America/New_York" }),
    field("owners", "Owners", "relation", { table: "people", multiple: true })];
  table.defaultView.view.fieldOrder = table.fields.map(item => item.id);
}

it("types a date-only value and reads a localized date without a timestamp", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library" } }], false, undefined, withKinds);
  const due = await screen.findByRole("gridcell", { name: "Due · r1" });
  await user.click(due);
  await user.keyboard("{Enter}2026-12-01{Enter}");
  expect(rows[0].values.due).toBe("2026-12-01");
  expect(due.textContent).toBe("1 Dec 2026");
  expect(writes[0].updates?.[0]).toMatchObject({ row: "r1", set: { due: "2026-12-01" }, expectMissing: ["due"] });
});

it("toggles a checkbox with Space in one guarded write and no popover", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", done: false } }], false, undefined, withKinds);
  const done = await screen.findByRole("gridcell", { name: "Done · r1" });
  await user.click(screen.getByRole("gridcell", { name: "Assignee · r1" }));
  await user.keyboard("{ArrowRight}");
  expect(done.getAttribute("aria-selected")).toBe("true");
  const writesBeforeSpace = writes.length;
  await user.keyboard(" ");
  expect(writes.slice(writesBeforeSpace)).toHaveLength(1);
  expect(rows[0].values.done).toBe(true);
  expect(writes.at(-1)?.updates?.[0]).toMatchObject({ row: "r1", set: { done: true }, expect: { done: false } });
  expect(within(done).getByRole("checkbox").getAttribute("aria-checked")).toBe("true");
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("shows the pending checkbox and ignores the second Space while writing", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", done: false } }], false, undefined, withKinds);
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  let release!: () => void;
  const reply = new Promise<void>(resolve => { release = resolve; });
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: unknown) => {
    await reply;
    return patch(path, options);
  });
  const done = await screen.findByRole("gridcell", { name: "Done · r1" });
  await user.click(screen.getByRole("gridcell", { name: "Assignee · r1" }));
  await user.keyboard("{ArrowRight}  ");
  expect(done.getAttribute("aria-busy")).toBe("true");
  expect(within(done).getByRole("checkbox").getAttribute("aria-checked")).toBe("true");
  expect(vi.mocked(client.PATCH)).toHaveBeenCalledTimes(1);
  await act(async () => { release(); });
  await waitFor(() => expect(done.getAttribute("aria-busy")).toBeNull());
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(rows[0].values.done).toBe(true);
});

it("does not open an editor or write when typing in an audit cell", async () => {
  const user = userEvent.setup();
  const updatedAt = "2026-11-26T19:30:00+08:00";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Northstar Studio", updated: updatedAt } }], false, undefined, withKinds);
  const updated = await screen.findByRole("gridcell", { name: "Updated · r1" });
  await user.click(updated);
  await user.keyboard("x");
  expect(rows[0].values.updated).toBe(updatedAt);
  expect(writes).toHaveLength(0);
  expect(within(updated).queryByRole("textbox")).toBeNull();
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.keyboard("{Enter}");
  const audit = screen.getByRole("dialog", { name: "Updated" });
  expect(within(audit).getByText("26 Nov 2026 19:30")).toBeTruthy();
  await user.click(within(audit).getByRole("button", { name: wt("Copy") }));
  expect(await navigator.clipboard.readText()).toBe(updatedAt);
  expect(writes).toHaveLength(0);
});

it("edits a URL inline and opens only a web URL", async () => {
  const user = userEvent.setup();
  const open = vi.spyOn(window, "open").mockReturnValue(null);
  const originalPlatform = Object.getOwnPropertyDescriptor(window.navigator, "platform");
  const originalUAData = Object.getOwnPropertyDescriptor(window.navigator, "userAgentData");
  const setPlatform = (platform: string) => {
    Object.defineProperty(window.navigator, "userAgentData", { configurable: true, value: undefined });
    Object.defineProperty(window.navigator, "platform", { configurable: true, value: platform });
  };
  try {
    const { rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", site: "https://example.test/notes#section" } }], false, undefined, withKinds);
    const website = await screen.findByRole("gridcell", { name: "Website · r1" });
    const openLink = await within(website).findByRole("link", { name: wt("Open"), hidden: true });
    expect(openLink.getAttribute("href")).toBe("https://example.test/notes#section");
    setPlatform("Win32");
    await user.keyboard("{Control>}");
    await user.click(website);
    await user.keyboard("{/Control}");
    expect(open).toHaveBeenCalledWith("https://example.test/notes#section", "_blank", "noopener,noreferrer");
    open.mockClear();
    setPlatform("MacIntel");
    await user.keyboard("{Meta>}");
    await user.click(website);
    await user.keyboard("{/Meta}");
    expect(open).toHaveBeenCalledWith("https://example.test/notes#section", "_blank", "noopener,noreferrer");
    await user.keyboard("{Enter}");
    expect(within(website).getByRole("textbox").getAttribute("value")).toBe("https://example.test/notes#section");
    await user.clear(within(website).getByRole("textbox"));
    await user.keyboard("javascript:alert(1){Enter}");
    expect(rows[0].values.site).toBe("javascript:alert(1)");
    expect(within(website).queryByRole("link", { hidden: true })).toBeNull();
  } finally {
    if (originalPlatform) Object.defineProperty(window.navigator, "platform", originalPlatform);
    else delete (window.navigator as unknown as Record<string, unknown>).platform;
    if (originalUAData) Object.defineProperty(window.navigator, "userAgentData", originalUAData);
    else delete (window.navigator as unknown as Record<string, unknown>).userAgentData;
  }
});

it("searches relation titles with real input and stores the chosen row ID", async () => {
  const user = userEvent.setup();
  const { rows, writes, relationSearches } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library" } }], false, undefined, withKinds);
  const assignee = await screen.findByRole("gridcell", { name: "Assignee · r1" });
  await user.click(assignee);
  await user.keyboard("{Enter}林");
  const choice = await screen.findByRole("option", { name: "林晓 Design" });
  expect(choice.textContent).not.toContain("row_");
  expect(relationSearches.at(-1)).toEqual({ field: "name", op: "contains", value: "林" });
  await user.keyboard("{Enter}");
  expect(rows[0].values.assignee).toBe("row_lin");
  expect(writes[0].updates?.[0]).toMatchObject({ set: { assignee: "row_lin" }, expectMissing: ["assignee"] });
  expect(assignee.textContent).toBe("林晓");
});

it("picks a Library document and displays a name instead of its path or ID", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Northstar Studio" } }], false, undefined, withKinds);
  const brief = await screen.findByRole("gridcell", { name: "Brief · r1" });
  await user.click(brief);
  await user.keyboard("{Enter}");
  const tree = within(await screen.findByRole("dialog", { name: wt("PageLinkProperty") }));
  await user.click(await tree.findByRole("button", { name: `${wt("Expand")} Projects` }));
  await user.click(await tree.findByRole("button", { name: "Design handbook" }));
  expect(rows[0].values.brief).toBe(handbook.id);
  expect(writes[0].updates?.[0]).toMatchObject({ set: { brief: handbook.id }, expectMissing: ["brief"] });
  expect(brief.textContent).toBe("Design handbook");
});

it("disambiguates distinct related rows with the same title and commits multiple choices once", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library" } }], false, undefined, withKinds);
  const owners = await screen.findByRole("gridcell", { name: "Owners · r1" });
  await user.click(owners);
  await user.keyboard("{Enter}Ada");
  expect(await screen.findByRole("option", { name: "Ada rstabc Engineering" })).toBeTruthy();
  expect(screen.getByRole("option", { name: "Ada herxyz Research" })).toBeTruthy();
  await user.keyboard("{ArrowDown}{Enter}林");
  await screen.findByRole("option", { name: "林晓 Design" });
  await user.keyboard("{Enter}");
  expect(writes).toHaveLength(0);
  await user.keyboard("{Tab}");
  expect(writes).toHaveLength(1);
  expect(rows[0].values.owners).toEqual(["row_otherxyz", "row_lin"]);
  expect(owners.textContent).toBe("Adaherxyz林晓");
});

it("uses the month calendar from the keyboard, Escape cancels, and Clear removes the date", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", due: "2026-12-01" } }], false, undefined, withKinds);
  const due = await screen.findByRole("gridcell", { name: "Due · r1" });
  await user.click(due);
  await user.keyboard("{Enter}{ArrowDown}{ArrowRight}{Enter}");
  expect(rows[0].values.due).toBe("2026-12-02");
  await user.keyboard("{Enter}{Control>}a{/Control}2027-01-01{Escape}");
  expect(rows[0].values.due).toBe("2026-12-02");
  expect(writes).toHaveLength(1);
  await user.keyboard("{Enter}");
  await user.click(screen.getByRole("button", { name: wt("Clear") }));
  expect(rows[0].values).not.toHaveProperty("due");
  expect(writes[1].updates).toEqual([{ row: "r1", unset: ["due"], expect: { due: "2026-12-02" } }]);
});

it("clears date, relation, checkbox and page link in one removal while leaving audit alone", async () => {
  const user = userEvent.setup();
  const initial = { name: "One task", due: "2026-12-01", assignee: "row_lin", done: null, brief: handbook.id, updated: "2026-11-26T19:30:00+08:00" };
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { ...initial } }], false, undefined, withKinds);
  await user.click(await screen.findByRole("gridcell", { name: "Due · r1" }));
  await user.keyboard("{Shift>}{ArrowRight>5/}{/Shift}{Backspace}");
  expect(writes).toHaveLength(1);
  expect(writes[0].updates).toEqual([{ row: "r1", unset: ["due", "assignee", "done", "brief"], expect: { due: initial.due, assignee: initial.assignee, done: null, brief: handbook.id } }]);
  expect(rows[0].values).toEqual({ name: initial.name, updated: initial.updated });
});

it("types into an empty title, commits and moves down", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r2" });
  await user.click(title);
  await user.keyboard("Dune{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("Dune"));
  expect(writes[0].updates?.[0]).toMatchObject({ row: "r2", set: { name: "Dune" } });
  expect(writes[0].updates?.[0].expect?.name).toBe("");
  expect(screen.getByRole("gridcell", { name: "Name · r3" }).getAttribute("aria-selected")).toBe("true");
  expect(screen.queryByRole("region", { name: wt("Receipt") })).toBeNull();
  expect(screen.queryByRole("status")).toBeNull();
});

it("creates a property only after its type and name are chosen", async () => {
  const user = userEvent.setup();
  const { fieldAdds } = setup();
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: wt("AddField") }));
  await user.click(screen.getByRole("menuitem", { name: "Date" }));
  expect(fieldAdds).toHaveLength(0);
  await user.type(screen.getByRole("textbox", { name: wt("PropertyName") }), "Kickoff");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(fieldAdds).toEqual([{ name: "Kickoff", kind: "date" }]));
});

it.each([
  ["InsertLeft", { before: "amount" }],
  ["InsertRight", { after: "amount" }],
  ["DuplicateField", { after: "amount" }],
] as const)("%s keeps its relative position and opens the field from the receipt after concurrent rename", async (entry, position) => {
  const user = userEvent.setup();
  const { table } = setup();
  const post = mockPost().getMockImplementation()!;
  const requests: unknown[] = [];
  mockPost().mockImplementation(async (path, options) => {
    if (!path.endsWith("/fields")) return post(path, options);
    const body = options.body as { field: FieldInfo; requestID: string };
    requests.push(body);
    table.fields.push({ ...table.fields[1], id: "created-field", name: "Renamed by another editor", kind: body.field.kind }, { ...table.fields[1], id: "namesake-field", name: body.field.name });
    table.defaultView.view.fieldOrder.splice("before" in position ? 1 : 2, 0, "created-field");
    table.defaultView.view.fieldOrder.push("namesake-field");
    table.definitionETag = "d3";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, fieldID: "created-field", definitionETag: "d2", action: "add", status: "applied" }] });
  });
  await user.click(await screen.findByRole("button", { name: `Amount · ${wt("FieldSettings")}` }));
  await user.click(await screen.findByRole("menuitem", { name: entry === "DuplicateField" ? wt("DuplicatePropertyMenu") : wt(entry) }));
  const editor = await screen.findByRole("textbox", { name: `${wt("Name")} · Renamed by another editor` });
  expect(document.activeElement).toBe(editor);
  expect(requests).toEqual([expect.objectContaining({ ifDefinitionETag: "d1", position, field: expect.objectContaining({ kind: entry === "DuplicateField" ? "number" : "text" }) })]);
  const columns = screen.getAllByRole("columnheader").map(header => header.dataset.field);
  expect(columns.indexOf("created-field") - columns.indexOf("amount")).toBe("before" in position ? -1 : 1);
  await user.keyboard("{Escape}");
  expect(vi.mocked(client.PATCH)).not.toHaveBeenCalled();
});

it("previews a lossless type change before applying it without confirmation", async () => {
  const user = userEvent.setup();
  const { table } = setup();
  const calls: Record<string, unknown>[] = [];
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    const body = JSON.parse(JSON.stringify(options)).body as Record<string, unknown> & { fields: string[] };
    if (!String(path).endsWith("/convert")) return rowsReply(table, body);
    calls.push(body);
    if (body.preview) return ok(changeImpact(table, 0, "amount"));
    table.definitionETag = "d2";
    table.fields[1].kind = "text";
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "convertField", status: "applied", fieldID: "amount", definitionETag: "d2" }] });
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: /Amount/ }));
  await user.click(screen.getByRole("menuitem", { name: /Number/ }));
  await user.click(screen.getByRole("menuitemradio", { name: "Text" }));
  expect(calls).toHaveLength(2);
  expect(calls[0]).toMatchObject({ preview: true, to: { kind: "text" } });
  expect(calls[1]).toMatchObject({ to: { kind: "text" } });
  expect(calls[1]).not.toHaveProperty("force");
  expect(screen.queryByRole("dialog")).toBeNull();
  const header = await screen.findByRole("button", { name: /Amount/ });
  expect(header.textContent).toBe("Amount");
  expect(header.querySelector("svg.lucide-text-align-start")).not.toBeNull();
});

it("confirms only the service-reported losses and sends force after review", async () => {
  const user = userEvent.setup();
  const initialRows = Array.from({ length: 50 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { notes: index < 11 ? `about ${index + 1}h` : String(index + 1), amount: index + 10, score: (index + 1) / 100 },
  }));
  const { rows, table } = setup(initialRows, false, undefined, current => {
    current.fields[0] = { ...current.fields[0], id: "notes", name: "Notes", kind: "text" };
    current.defaultView.view.fieldOrder[0] = "notes";
    current.primary = "notes";
  });
  const unchangedValues = rows.map(row => ({ amount: row.values.amount, score: row.values.score }));
  const calls: Record<string, unknown>[] = [];
  let commits = 0;
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    const request = JSON.parse(JSON.stringify(options)) as { body: Record<string, unknown> & { fields: string[]; preview?: boolean; force?: boolean; to: { kind: string } }; params: { path: { fid: string } } };
    const { body } = request;
    const fieldID = request.params.path.fid;
    if (!String(path).endsWith("/convert")) return rowsReply(table, body);
    calls.push({ ...body, fid: fieldID });
    if (body.preview) return ok({ ...changeImpact(table, 11, fieldID), samples: initialRows.slice(0, 3).map(row => ({ rowID: row.rowID, before: row.values.notes, afterMissing: true })) });
    commits++;
    table.definitionETag = "d2";
    const field = table.fields.find(item => item.id === fieldID)!;
    field.kind = body.to.kind;
    for (const row of rows) {
      const value = row.values[fieldID];
      if (typeof value !== "string") continue;
      const numeric = Number(value);
      if (Number.isFinite(numeric)) row.values[fieldID] = numeric;
      else delete row.values[fieldID];
    }
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "convertField", status: "applied", fieldID, definitionETag: "d2" }] });
  });
  await screen.findByRole("gridcell", { name: "Notes · r1" });
  await user.click(screen.getByRole("button", { name: /Notes/ }));
  await user.click(screen.getByRole("menuitem", { name: /Text/ }));
  expect(screen.getByRole("menu", { name: "Notes" })).toBeTruthy();
  const types = within(screen.getByRole("menu", { name: wt("Type") }));
  expect(types.getByRole("menuitemradio", { name: "Text", checked: true })).toBeTruthy();
  await user.click(types.getByRole("menuitemradio", { name: "Number" }));
  const confirm = await screen.findByRole("button", { name: /^Clear \d+ cells and change$/ });
  const dialog = screen.getByRole("dialog", { name: "Change Notes to Number?" });
  expect(within(dialog).getAllByText("Change Notes to Number?")).toHaveLength(1);
  expect(document.activeElement).toBe(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(confirm.textContent).toBe("Clear 11 cells and change");
  expect(screen.getByRole("dialog").textContent).toContain("11 of 50 rows");
  expect(screen.getByRole("dialog").textContent).toContain("8 more…");
  expect(screen.getByRole("dialog").textContent).not.toMatch(/convertField|field_[a-z0-9]+|invalid_number/);
  await user.click(confirm);
  await waitFor(() => expect(commits).toBe(1));
  expect(calls).toHaveLength(2);
  expect(calls[1]).toMatchObject({ force: true, ifTableMatch: table.tableETag });
  expect(calls[1]).toHaveProperty("fid", "notes");
  expect(rows.slice(0, 11).every(row => !Object.hasOwn(row.values, "notes"))).toBe(true);
  expect(rows.slice(11).map(row => row.values.notes)).toEqual(Array.from({ length: 39 }, (_, index) => index + 12));
  expect(rows.map(row => ({ amount: row.values.amount, score: row.values.score }))).toEqual(unchangedValues);
});

it("replaces stale loss counts and blocks confirmation for one second", async () => {
  const user = userEvent.setup();
  const { table } = setup();
  const commits: Record<string, unknown>[] = [], calls: Record<string, unknown>[] = [];
  let settleCell!: () => void;
  vi.spyOn(client, "PATCH").mockImplementationOnce(() => new Promise<never>(resolve => {
    settleCell = () => resolve(ok({ status: "failed", error: { code: "cell_conflict" } }));
  }));
  let serverVersion = "table-v1";
  let losses = 11;
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    const request = JSON.parse(JSON.stringify(options)) as { body: Record<string, unknown> & { fields: string[]; preview?: boolean; force?: boolean; ifTableMatch?: string }; params: { path: { fid: string } } };
    const body = request.body;
    if (!String(path).endsWith("/convert")) return rowsReply(table, body);
    calls.push({ ...body, fid: request.params.path.fid });
    if (body.preview) {
      const impact = changeImpact(table, losses, "name");
      impact.tableETag = serverVersion;
      return ok(impact);
    }
    if (body.ifTableMatch && body.ifTableMatch !== serverVersion) return ok({ status: "failed", committed: false, requestID: body.requestID, items: [], error: { code: "etag_conflict", currentETag: serverVersion } });
    commits.push(body);
    table.definitionETag = "d2";
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "convertField", status: "applied", fieldID: "name", definitionETag: "d2" }] });
  });
  const amount = await screen.findByRole("gridcell", { name: "Amount · r1" });
  await user.click(amount);
  await user.keyboard("27{Enter}");
  await waitFor(() => expect(amount.textContent).toContain("27"));
  await user.click(screen.getByRole("button", { name: /Name/ }));
  await user.click(screen.getByRole("menuitem", { name: /Text/ }));
  await user.click(screen.getByRole("menuitemradio", { name: "Number" }));
  const first = await screen.findByRole("button", { name: /Clear 11 cells and change/ });
  serverVersion = "table-v2";
  losses = 12;
  vi.useFakeTimers();
  await act(async () => { fireEvent.click(first); await Promise.resolve(); await Promise.resolve(); });
  expect(commits).toHaveLength(0);
  expect(calls).toHaveLength(3);
  expect(calls[1]).toMatchObject({ force: true, ifTableMatch: "table-v1", fid: "name" });
  expect(calls[2]).toMatchObject({ preview: true, fid: "name" });
  expect(amount.textContent).toContain("27");
  const updated = screen.getByRole("button", { name: /Clear 12 cells and change/ });
  expect((updated as HTMLButtonElement).disabled).toBe(true);
  await act(async () => { vi.advanceTimersByTime(999); });
  expect((updated as HTMLButtonElement).disabled).toBe(true);
  await act(async () => { vi.advanceTimersByTime(1); });
  expect((updated as HTMLButtonElement).disabled).toBe(false);
  fireEvent.click(updated);
  await act(async () => { await Promise.resolve(); await Promise.resolve(); });
  expect(commits).toHaveLength(1);
  expect(commits[0]).toMatchObject({ force: true, ifTableMatch: "table-v2" });
  expect(calls).toHaveLength(4);
  await act(async () => { settleCell(); });
  const kept = screen.getByRole("gridcell", { name: "Amount · r1" });
  expect(kept.textContent).toContain("27");
  expect(kept.getAttribute("title")).toBe(wt("Conflict"));
});

it("previews deleted cells when the confirmation opens", async () => {
  const user = userEvent.setup();
  const { table } = setup();
  const calls: Record<string, unknown>[] = [];
  vi.spyOn(client, "DELETE").mockImplementation(async (_path, options) => {
    const request = JSON.parse(JSON.stringify(options)) as { params: { query: Record<string, unknown>; header: Record<string, string> } };
    calls.push(request.params.query);
    if (request.params.query.preview) return ok(changeImpact(table, 13, "score", "removeField"));
    table.definitionETag = "d2";
    table.fields = table.fields.filter(field => field.id !== "score");
    table.defaultView.view.fieldOrder = table.defaultView.view.fieldOrder.filter(id => id !== "score");
    return ok({ status: "committed", committed: true, requestID: request.params.header["Idempotency-Key"], items: [{ nodeID: table.id, action: "removeField", status: "applied", fieldID: "score", definitionETag: "d2" }] });
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: /Score/ }));
  await user.click(screen.getByRole("menuitem", { name: wt("DeletePropertyMenu") }));
  expect(calls).toEqual([expect.objectContaining({ preview: true })]);
  expect(screen.getByRole("dialog").textContent).toContain("13 cells will be deleted");
  const confirm = screen.getByRole("button", { name: "Delete property" });
  await user.click(confirm);
  await waitFor(() => expect(calls).toHaveLength(2));
  expect(calls[1]).not.toHaveProperty("preview");
  expect(calls[1]).toMatchObject({ force: true, ifTableMatch: table.tableETag });
});

it.each(["amount", ""])('replaces a stale primary deletion preview on row refresh and commits the reviewed replacement "%s"', async replacement => {
  const user = userEvent.setup();
  const { table, rows, cache } = setup();
  const requests: Record<string, unknown>[] = [];
  let finishStale!: (response: never) => void;
  vi.spyOn(client, "DELETE").mockImplementation(async (_path, options) => {
    const { params } = options as { params: { query: Record<string, unknown>; header: Record<string, string> } };
    const query = JSON.parse(JSON.stringify(params.query)) as typeof params.query;
    requests.push(query);
    if (query.preview) {
      if (requests.length === 1) return ok(changeImpact(table, 3, "name", "removeField"));
      if (requests.length === 2) return new Promise(resolve => { finishStale = resolve; });
      return ok({ ...changeImpact(table, 4, "name", "removeField"), views: [{ id: "follow", name: "Follow-up", part: "filter", effect: "needsRepair" }] });
    }
    table.primary = replacement || null;
    table.fields = table.fields.filter(field => field.id !== "name");
    table.defaultView.view.fieldOrder = table.defaultView.view.fieldOrder.filter(field => field !== "name");
    table.definitionETag = "d2";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    return ok({ status: "committed", committed: true, requestID: params.header["Idempotency-Key"], items: [{ nodeID: table.id, fieldID: "name", definitionETag: "d2", action: "removeField", status: "applied" }] });
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: `Name · ${wt("FieldSettings")}` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeletePropertyMenu") }));
  const dialog = within(await screen.findByRole("dialog"));
  await dialog.findByText(/3 cells will be deleted/);
  const primary = dialog.getByRole("combobox", { name: wt("Replacement") });
  expect(primary).toHaveProperty("value", "");
  await user.selectOptions(primary, replacement || "amount");
  await waitFor(() => expect(requests).toHaveLength(2));
  if (!replacement) {
    await user.selectOptions(primary, "");
    await dialog.findByText(/4 cells will be deleted/);
  }
  const requestsBeforeRefresh = requests.length;
  table.tableETag = "t2";
  rows[0].etag = "e-refreshed";
  await act(async () => { await cache.refetchQueries({ queryKey: ["table-core"] }); });
  await waitFor(() => expect(requests).toHaveLength(requestsBeforeRefresh + 1));
  await act(async () => finishStale(ok({ ...changeImpact(table, 99, "name", "removeField"), tableETag: "t1", views: [{ id: "gone", name: "Stale view", part: "filter", effect: "needsRepair" }] })));
  expect(dialog.queryByText(/99 cells will be deleted/)).toBeNull();
  expect(dialog.getByText(/4 cells will be deleted/)).toBeTruthy();
  expect(within(dialog.getByRole("list", { name: wt("Views") })).getByText(`Follow-up · ${wt("RepairView")}`)).toBeTruthy();
  expect(dialog.queryByText(/Stale view/)).toBeNull();
  expect(vi.mocked(client.PATCH)).not.toHaveBeenCalled();
  await user.click(dialog.getByRole("button", { name: "Delete property" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  const wire = replacement ? { replacementPrimary: replacement } : {};
  expect(requests.at(-2)).toEqual({ ifDefinitionETag: "d1", preview: true, ...wire });
  expect(requests.at(-1)).toEqual({ ifDefinitionETag: "d1", force: true, ifTableMatch: "t2", ...wire });
});

it("preserves the original on Enter and commits appended text with Tab", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const first = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(first);
  await user.keyboard("{Enter} Messiah{Tab}");
  await waitFor(() => expect(rows[0].values.name).toBe("Dune Messiah"));
  expect(screen.getByRole("gridcell", { name: "Amount · r1" }).getAttribute("aria-selected")).toBe("true");
});

it("discards Escape without writing", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard("X{Escape}");
  expect(rows[0].values.name).toBe("Dune");
  expect(writes).toHaveLength(0);
  expect(document.activeElement?.getAttribute("aria-label")).toBe(wt("TableSelectionProxy"));
});

it("moves three cells with Tab without focusing the row action", async () => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  setup(undefined, false, openRow);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard("{Tab}");
  await user.keyboard("{Tab}");
  await user.keyboard("{Tab}");
  expect(screen.getByRole("gridcell", { name: "Name · r2" }).getAttribute("aria-selected")).toBe("true");
  expect(document.activeElement?.getAttribute("aria-label")).toBe(wt("TableSelectionProxy"));
  expect(openRow).not.toHaveBeenCalled();
});

it("keeps an invalid number in the editor and sends no write", async () => {
  const user = userEvent.setup();
  const { writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Amount · r1" }));
  await user.keyboard("12x{Enter}");
  expect(writes).toHaveLength(0);
  expect((await screen.findByRole("alert")).textContent).toBe(wt("InvalidNumber"));
  act(() => chooseLocale("zh-Hans"));
  await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(wt("InvalidNumber")));
  expect(writes).toHaveLength(0);
  expect((screen.getByRole("textbox", { name: "Amount" }) as HTMLInputElement).value).toBe("12x");
});

it("keeps unknown edits beside the cell and retries with the same request ID", async () => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys, failNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  failNext(new TypeError("network down"));
  await user.click(title);
  await user.keyboard("{Enter}!{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByText(wt("UnknownCellWrite"))).toBeTruthy();
  expect(title.textContent).toContain("Dune!");
  expect(screen.getByRole("gridcell", { name: "Name · r1", selected: true })).toBe(title);
  expect(title.querySelector(`[aria-label="${wt("NotSaved")}"]`)).toBeTruthy();
  await user.tab();
  expect(document.activeElement).toBe(within(popover).getByRole("button", { name: wt("CheckResult") }));
  await user.click(within(popover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Dune!") );
  expect(writes).toHaveLength(2);
  expect(requestKeys[0]).toBe(requestKeys[1]);
});

it("selects the last row's last cell with Meta+End", async () => {
  const user = userEvent.setup();
  setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Meta>}{End}{/Meta}");
  const destination = screen.getByRole("gridcell", { name: "Score · r3", selected: true });
  expect(destination.textContent).toContain("0.1");
});

it("keeps a pending cell draft on its row after the number sort moves it", async () => {
  const user = userEvent.setup();
  const { failNext, writes, rows } = setup();
  failNext(new TypeError("network down"));
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Enter}!{Enter}");
  const status = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(status).getByText(wt("UnknownCellWrite"))).toBeTruthy();
  await user.keyboard("{Escape}");
  await user.click(screen.getByRole("button", { name: /^(Sort|排序)$/ }));
  await user.selectOptions(within(screen.getByRole("dialog")).getByRole("combobox"), "amount");
  const titles = () => screen.getAllByRole("gridcell", { name: /^Name ·/ }).map(cell => cell.querySelector("[data-cell-value]")?.textContent);
  await waitFor(() => expect(titles()).toEqual(["Later", "", "Dune!"]));
  expect(writes.filter(write => write.updates).flatMap(write => write.updates)).toMatchObject([{ row: "r1", set: { name: "Dune!" } }]);
  expect(rows[0].values.name).toBe("Dune");
  expect(screen.getByRole("gridcell", { name: "Name · r1" }).getAttribute("title")).toBe(wt("WriteFailed"));
});

it("checks an unknown receipt by request ID without issuing another write", async () => {
  const user = userEvent.setup();
  const { writes, receiptLookups, failNext, requestKeys } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  failNext(new TypeError("network down"));
  await user.click(title);
  await user.keyboard("{Enter}!{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(popover).getByRole("button", { name: wt("CheckResult") }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  expect(receiptLookups).toEqual([requestKeys[0]]);
  expect(writes).toHaveLength(1);
});

it("keeps a schema-changed draft separate from its same-name replacement until explicit reselection", async () => {
  const user = userEvent.setup();
  const { table, rows, writes } = setup();
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  const attempted: unknown[] = [];
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    attempted.push(options.body);
    if (attempted.length !== 1) return patch(path, options);
    table.fields[0] = { ...table.fields[0], id: "replacement" };
    table.primary = "replacement";
    table.defaultView.view.fieldOrder[0] = "replacement";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    table.definitionETag = "d2";
    rows[0].values = { replacement: "Fresh Name", amount: 15 };
    return ok({ status: "failed", items: [], error: { code: "schema_changed", message: "Name was removed" } });
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = within(screen.getByRole("region", { name: wt("Details") }));
  await user.click(await peek.findByRole("button", { name: "Dune" }));
  await user.clear(peek.getByRole("textbox", { name: "Name" }));
  await user.type(peek.getByRole("textbox", { name: "Name" }), "Keep this text{Enter}");
  const replacement = await peek.findByRole("button", { name: "Fresh Name" });
  const recovery = within(await peek.findByRole("alert"));
  expect(recovery.getByText(text => text.includes(translateWorkspaceError("schema_changed", "Name was removed")))).toBeTruthy();
  expect(recovery.getByText("Keep this text")).toBeTruthy();
  expect(recovery.queryByRole("button", { name: wt("Retry") })).toBeNull();
  expect(attempted).toEqual([expect.objectContaining({ ifDefinitionETag: "d1", updates: [{ row: "r1", set: { name: "Keep this text" }, expect: { name: "Dune" } }] })]);
  await user.click(recovery.getByRole("button", { name: wt("Discard") }));
  await user.click(replacement);
  await user.clear(peek.getByRole("textbox", { name: "Name" }));
  await user.type(peek.getByRole("textbox", { name: "Name" }), "Selected again{Enter}");
  await peek.findByRole("button", { name: "Selected again" });
  expect(writes).toEqual([expect.objectContaining({ ifDefinitionETag: "d2", updates: [{ row: "r1", set: { replacement: "Selected again" }, expect: { replacement: "Fresh Name" } }] })]);
});

it("compares a removed option by its original ID, then compares missing only after Keep my value", async () => {
  const user = userEvent.setup();
  const { table, rows, writes, returnNext } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_pilot" } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = within(screen.getByRole("region", { name: wt("Details") }));
  await user.click(await peek.findByRole("button", { name: "Pilot" }));
  await user.keyboard("Enterprise");
  table.fields[1].config.options = table.fields[1].config.options!.filter(option => option.id !== "opt_pilot");
  delete rows[0].values.status;
  returnNext({ status: "failed", items: [], error: { code: "cell_conflict", message: "Option was removed", current: {}, currentMissing: ["status"] } });
  await user.keyboard("{Enter}");
  expect(writes).toHaveLength(1);
  await user.click(await peek.findByRole("button", { name: "Enterprise" }));
  const conflict = within(await screen.findByRole("dialog", { name: wt("WriteStatus") }));
  expect(conflict.getByText("opt_pilot")).toBeTruthy();
  expect(conflict.getByText(wt("EmptyValue"))).toBeTruthy();
  expect(writes[0].updates).toEqual([{ row: "r1", set: { status: "opt_enterprise" }, expect: { status: "opt_pilot" } }]);
  expect(writes).toHaveLength(1);
  await user.click(conflict.getByRole("button", { name: wt("KeepMine") }));
  await peek.findByRole("button", { name: "Enterprise" });
  expect(writes).toHaveLength(2);
  expect(writes[1].updates).toEqual([{ row: "r1", set: { status: "opt_enterprise" }, expectMissing: ["status"] }]);
});

it("requires a new selection when an option in an open editor is replaced by a namesake", async () => {
  const user = userEvent.setup();
  const { table, rows, writes, cache } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", tags: ["opt_pilot"] } }], false, undefined, withOptions);
  const cell = await screen.findByRole("gridcell", { name: "Tags · r1" });
  await user.click(cell);
  await user.keyboard("{Enter}Enterprise{Enter}");
  expect(screen.getByRole("button", { name: `${wt("Remove")} Enterprise` })).toBeTruthy();
  table.fields[2].config.options = [table.fields[2].config.options![0], { id: "opt_replacement", name: "Enterprise", color: "blue" }];
  table.definitionETag = "d2";
  await act(() => cache.invalidateQueries({ queryKey: ["table-core", table.id, "table"], exact: true }));
  await screen.findByRole("button", { name: `${wt("Remove")} opt_enterprise` });
  await user.keyboard("{Escape}");
  expect(await screen.findByText(wt("ChooseAgain"))).toBeTruthy();
  expect(writes).toEqual([]);
  const current = screen.getByRole("gridcell", { name: "Tags · r1" });
  await user.click(await within(current).findByText("Pilot"));
  await user.keyboard("{Enter}Enterprise");
  await user.click(await within(screen.getByRole("listbox", { name: "Tags" })).findByRole("button", { name: "Enterprise" }));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(rows[0].values.tags).toEqual(["opt_pilot", "opt_replacement"]));
  expect(writes).toEqual([expect.objectContaining({ ifDefinitionETag: "d2", updates: [{ row: "r1", set: { tags: ["opt_pilot", "opt_replacement"] }, expect: { tags: ["opt_pilot"] } }] })]);
});

it("keeps a validation refusal in the cell with the service reason", async () => {
  const user = userEvent.setup();
  const { returnNext, writes } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  returnNext({ status: "failed", error: { code: "invalid_value", message: "Enter a number." }, items: [] });
  await user.click(title);
  await user.keyboard("{Enter}bad{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByText(translateWorkspaceError("invalid_value", "Enter a number."))).toBeTruthy();
  expect(title.className).toContain("ring-destructive");
  expect(title.textContent).toContain("Dunebad");
  expect(writes).toHaveLength(1);
});

it("shows a properties-changed banner when the definition ETag advances", async () => {
  const user = userEvent.setup();
  const { table, cache } = setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Enter}Kept draft");
  table.definitionETag = "d2";
  cache.setQueryData(["table-core", table.id, "table"], table);
  expect((await screen.findByText(wt("PropertiesChangedElsewhere"))).textContent).toContain(wt("PropertiesChangedElsewhere"));
  expect(await screen.findByRole("textbox", { name: "Name" })).toHaveProperty("value", "DuneKept draft");
});

it("shows conflicts with three values and lets the user use current or keep mine", async () => {
  const user = userEvent.setup();
  const { rows, writes, returnNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const conflict = (name: string) => ({ status: "failed", error: { code: "cell_conflict", message: "Observed cells differ", current: { name } }, items: [] });
  returnNext(conflict("A changed title"));
  await user.click(title);
  await user.keyboard("{Enter}Mine{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByText(wt("ChangedWhileEditing"))).toBeTruthy();
  expect(within(popover).getByText("Original")).toBeTruthy();
  expect(within(popover).getByText("Dune")).toBeTruthy();
  expect(within(popover).getByText("Yours")).toBeTruthy();
  expect(within(popover).getByText("Current")).toBeTruthy();
  expect(within(popover).getByText("DuneMine")).toBeTruthy();
  expect(within(popover).getAllByText("A changed title")).toHaveLength(1);
  expect(title.className).toContain("after:bg-warning");
  await user.click(within(popover).getByRole("button", { name: wt("UseCurrent") }));
  expect(title.textContent).toContain("A changed title");
  expect(writes).toHaveLength(1);

  returnNext(conflict("Another title"));
  await user.click(title);
  await user.keyboard("{Enter}Kept{Enter}");
  const secondPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(secondPopover).getByRole("button", { name: wt("KeepMine") }));
  await waitFor(() => expect(rows[0].values.name).toBe("A changed titleKept"));
  expect(writes.at(-1)?.updates?.[0]).toMatchObject({ expect: { name: "Another title" }, set: { name: "A changed titleKept" } });
});

it("does not overwrite a third change when Keep my value compared an earlier one", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  const compared: unknown[] = [];
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    const { updates: [update] } = options.body as { updates: { expect?: Record<string, unknown> }[] };
    const expected = update.expect?.name;
    compared.push(expected);
    return rows[0].values.name === expected ? patch(path, options) : ok({ status: "failed", items: [], error: { code: "cell_conflict", current: { name: rows[0].values.name } } });
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  rows[0].values.name = "First remote edit";
  await user.keyboard("Mine{Enter}");
  const conflict = within(await screen.findByRole("dialog", { name: wt("WriteStatus") }));
  await conflict.findByText("First remote edit");
  rows[0].values.name = "Second remote edit";
  await user.click(conflict.getByRole("button", { name: wt("KeepMine") }));
  const refused = within(await screen.findByRole("dialog", { name: wt("WriteStatus") }));
  await refused.findByText("Second remote edit");
  expect(compared).toEqual(["Dune", "First remote edit"]);
  expect(writes).toEqual([]);
  expect(rows[0].values.name).toBe("Second remote edit");
});

it("inserts below the selected row and starts editing the new title", async () => {
  const user = userEvent.setup();
  const { rows, releaseInsert, insertStarted } = setup(undefined, true);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Brand new task");
  expect((screen.getByRole("textbox", { name: "Name" }) as HTMLInputElement).value).toBe("Brand new task");
  await waitFor(() => expect(insertStarted()).toBe(true));
  await user.keyboard("{Enter}");
  releaseInsert();
  await waitFor(() => expect(rows[1].rowID).toBe("r-new"));
  expect(rows[1].values.name).toBe("Brand new task");
  expect(rows).toHaveLength(4);
});

it("inserts exactly one row after the last view row via bottom NewRow and edits its title", async () => {
  const user = userEvent.setup();
  const { rows } = setup(undefined, false, undefined, table => {
    table.defaultView.view.sort = [{ field: "amount", desc: false }];
  });
  await user.click(await screen.findByRole("button", { name: wt("NewRow") }));
  const title = await screen.findByRole("textbox", { name: /^Name$/ });
  await waitFor(() => expect(document.activeElement).toBe(title));
  await user.keyboard("New title{Enter}");
  await waitFor(() => expect(rows).toHaveLength(4));
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r-new", "r2", "r3"]);
  await waitFor(() => expect(rows[1].values.name).toBe("New title"));
  const inserts = mockPost().mock.calls.filter(([path]) => path.endsWith("/rows"));
  expect(inserts.map(([, { body }]) => body)).toEqual([{ rows: [{}], ifDefinitionETag: "d1", position: { after: "r1" } }]);
});

it.each([
  { view: "default", count: 3, anchor: "r3" },
  { view: "filtered", count: 3, anchor: "r2" },
  { view: "multi-page", count: 502, anchor: "r502" },
].flatMap(view => ["double click", "repeated Enter"].map(gesture => ({ ...view, gesture }))))("sends one NewRow request during $gesture in a $view view", async ({ view, count, anchor, gesture }) => {
  const user = userEvent.setup();
  const initial = Array.from({ length: count }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}`, amount: count - index } }));
  const { rows, insertStarted, releaseInsert } = setup(initial, true, undefined, table => {
    if (view === "filtered") table.defaultView.view.filter = { field: "amount", op: "gt", value: 1 };
  });
  const add = await screen.findByRole<HTMLButtonElement>("button", { name: wt("NewRow") });
  await waitFor(() => expect(add.disabled).toBe(false));
  if (view === "multi-page") expect(screen.getByText(loadedCountLabel("500", "502"))).toBeTruthy();
  if (gesture === "repeated Enter") {
    add.focus();
    await user.keyboard("{Enter>3/}");
  } else await user.dblClick(add);
  await waitFor(() => expect(insertStarted()).toBe(true));

  const inserts = () => mockPost().mock.calls.filter(([path]) => path.endsWith("/rows")).map(([, { body }]) => body);
  const expected = [view === "multi-page" ? { rows: [{}], ifDefinitionETag: "d1" } : { rows: [{}], ifDefinitionETag: "d1", position: { after: anchor } }];
  expect(rows).toHaveLength(count);
  expect(inserts()).toEqual(expected);
  await act(async () => releaseInsert());
  await waitFor(() => expect(rows).toHaveLength(count + 1));
  expect(inserts()).toEqual(expected);
  expect(rows[rows.findIndex(row => row.rowID === "r-new") - 1].rowID).toBe(anchor);
});

it("inserts from the first page of a preview without loading the next page", async () => {
  const user = userEvent.setup();
  const initial = Array.from({ length: 11 }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}` } }));
  const { rows } = setup(initial, false, undefined, undefined, true);
  await screen.findByRole("button", { name: wt("More") });
  const add = screen.getByRole<HTMLButtonElement>("button", { name: wt("NewRow") });
  expect(add.disabled).toBe(false);
  await user.click(add);
  await waitFor(() => expect(rows.map(row => row.rowID).slice(-3)).toEqual(["r10", "r-new", "r11"]));
  expect(screen.queryByRole("gridcell", { name: "Name · r11" })).toBeNull();
});

it("keeps rows at 34px while editing", async () => {
  const user = userEvent.setup();
  setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  expect(title.closest("tr")?.style.height).toBe("34px");
  await user.dblClick(title);
  expect(screen.getByRole("textbox", { name: "Name" }).closest("tr")?.style.height).toBe("34px");
});

it("offers gutter full-row selection without row checkboxes and insert-below in the row menu", async () => {
  const user = userEvent.setup();
  const { rows, releaseInsert, insertStarted } = setup(undefined, true);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const firstRow = title.closest("tr")!;
  expect(screen.queryByRole("checkbox")).toBeNull();
  const gutter = firstRow.querySelector<HTMLElement>("[data-row-gutter]")!;
  fireEvent.pointerDown(gutter, { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  expect(gutter.getAttribute("data-row-selected")).toBe("true");
  expect(screen.getByText(/3 records · 1 selected/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Delete…" })).toBeNull();
  await user.click(within(firstRow).getByRole("button", { name: "Row actions r1" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Below") }));
  await waitFor(() => expect(insertStarted()).toBe(true));
  expect(screen.getByRole("textbox", { name: "Name" })).toBeTruthy();
  await user.keyboard("Inserted");
  await user.keyboard("{Enter}");
  releaseInsert();
  await waitFor(() => expect(rows).toHaveLength(4));
  expect(rows[1].values.name).toBe("Inserted");
});

it("selects contiguous full rows via gutter Shift+click and pointer drag, then batch copies and deletes from the row menu", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup(numberedRows(5));
  await screen.findByText("Order 1");
  const gutters = () => Array.from(document.querySelectorAll<HTMLElement>("[data-row-gutter]"));
  expect(screen.queryByRole("checkbox")).toBeNull();

  fireEvent.pointerDown(gutters()[0], { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  fireEvent.pointerDown(gutters()[2], { button: 0, buttons: 1, shiftKey: true, clientY: 112 });
  fireEvent.pointerUp(window, { button: 0, clientY: 112 });
  expect(gutters().slice(0, 3).every(el => el.getAttribute("data-row-selected") === "true")).toBe(true);
  expect(gutters()[3].getAttribute("data-row-selected")).toBe("false");
  expect(screen.getByText(/5 records · 3 selected/)).toBeTruthy();

  fireEvent.pointerDown(gutters()[1], { button: 0, buttons: 1, clientY: 78 });
  fireEvent.pointerMove(window, { buttons: 1, clientY: 146 });
  fireEvent.pointerUp(window, { button: 0, clientY: 146 });
  expect(gutters()[0].getAttribute("data-row-selected")).toBe("false");
  expect(gutters().slice(1, 4).every(el => el.getAttribute("data-row-selected") === "true")).toBe(true);
  expect(gutters()[4].getAttribute("data-row-selected")).toBe("false");

  const row2 = (await screen.findByRole("gridcell", { name: "Name · order-2" })).closest("tr")!;
  await user.click(within(row2).getByRole("button", { name: "Row actions order-2" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("CopyRows"), { count: 3 }) }));
  expect(await navigator.clipboard.readText()).toBe("Order 2\t\t\nOrder 3\t\t\nOrder 4\t\t");

  await user.click(within(row2).getByRole("button", { name: "Row actions order-2" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 3 }) }));
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByText("Delete 3 rows?", { exact: true })).toBeTruthy();
  expect(dialog.getAllByRole("listitem").map(item => item.textContent)).toEqual(["Order 2 · order-2", "Order 3 · order-3", "Order 4 · order-4"]);
  await user.click(dialog.getByRole("button", { name: "Delete" }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["order-1", "order-5"]));
  expect(deletions).toEqual([[{ row: "order-2", etag: "e2" }, { row: "order-3", etag: "e3" }, { row: "order-4", etag: "e4" }]]);
});

const refreshRows = async (cache: QueryClient) => act(async () => { await cache.refetchQueries({ queryKey: ["table-core"] }); });

it("re-prompts stale row deletion with updated version when a selected row changes before confirming", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup(numberedRows(3));
  await screen.findByText("Order 1");
  const gutters = Array.from(document.querySelectorAll<HTMLElement>("[data-row-gutter]"));
  fireEvent.pointerDown(gutters[0], { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  fireEvent.pointerDown(gutters[1], { button: 0, buttons: 1, shiftKey: true, clientY: 78 });
  fireEvent.pointerUp(window, { button: 0, clientY: 78 });
  await user.click(screen.getByRole("button", { name: "Row actions order-1" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 2 }) }));
  const dialog = within(await screen.findByRole("dialog"));
  const listed = dialog.getAllByRole("listitem");
  expect(listed).toHaveLength(2);
  expect(within(listed[0]).getByText("Order 1 · order-1")).toBeTruthy();
  expect(within(listed[1]).getByText("Order 2 · order-2")).toBeTruthy();
  rows[1] = { ...rows[1], etag: "e-peer", values: { name: "Order renamed" } };
  await user.click(dialog.getByRole("button", { name: "Delete" }));
  await dialog.findByText("Order renamed · order-2", { exact: true });
  expect(dialog.getByRole("alert").textContent).toContain("confirm again");
  expect(document.activeElement).toBe(dialog.getByRole("button", { name: "Cancel" }));
  expect(deletions).toEqual([[{ row: "order-1", etag: "e1" }, { row: "order-2", etag: "e2" }]]);
  expect(rows.map(row => row.rowID)).toEqual(["order-1", "order-2", "order-3"]);
  await user.click(dialog.getByRole("button", { name: "Delete" }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["order-3"]));
  expect(deletions[1]).toEqual([{ row: "order-1", etag: "e1" }, { row: "order-2", etag: "e-peer" }]);
});

it.each(["filtered", "sorted"])("keeps the inserted title editor below its anchor after a %s view reload", async mode => {
  const user = userEvent.setup();
  const startingRows = [
    { rowID: "r1", etag: "e1", values: { name: "Order 1", amount: 2 } },
    { rowID: "r2", etag: "e2", values: { name: "Order 2", amount: 1 } },
  ];
  const { rows, writes, tableQueries, releaseInsert, insertStarted } = setup(startingRows, true, undefined, table => {
    if (mode === "filtered") table.defaultView.view.filter = { field: "name", op: "contains", value: "Order" };
    else table.defaultView.view.sort = [{ field: "amount", desc: false }];
  });
  await user.click(await screen.findByRole("button", { name: "Row actions r1" }));
  await user.click(await screen.findByRole("menuitem", { name: "Insert below" }));
  await waitFor(() => expect(insertStarted()).toBe(true));
  const reads = tableQueries.length;
  await act(async () => { releaseInsert(); });
  await waitFor(() => expect(tableQueries.slice(reads).some(query => query.includeCount)).toBe(true));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: /^Name · pending-/ })).toBeNull());
  const title = screen.queryByRole("textbox", { name: "Name" });
  expect(title).not.toBeNull();
  expect(title!.closest("tr")?.previousElementSibling?.querySelector('[data-field="name"]')?.getAttribute("data-row")).toBe("r1");
  expect(document.activeElement).toBe(title);
  await user.keyboard("Order inserted{Enter}");
  expect(writes.flatMap(write => write.updates ?? [])).toEqual([{ row: "r-new", expectMissing: ["name"], set: { name: "Order inserted" } }]);
  expect(rows.map(row => [row.rowID, row.values.name])).toEqual([["r1", "Order 1"], ["r-new", "Order inserted"], ["r2", "Order 2"]]);
});

it("opens multiline grid text in a readable anchored editor and commits it once", async () => {
  const user = userEvent.setup();
  const original = "Long first line\nA second paragraph with exact spacing.";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: original } }]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Enter}");
  const editor = await screen.findByRole("textbox", { name: "Name" });
  const panel = editor.closest("[role=dialog]") as HTMLElement;
  expect(panel).toBeTruthy();
  expect(within(panel).getByText("Shift+Enter for a new line · Esc to cancel")).toBeTruthy();
  expect(panel.textContent).toContain("Ctrl ↵ Done");
  await user.clear(editor);
  await user.type(editor, "Long first line\nA second paragraph with exact spacing.\nFinal paragraph");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[0].values.name).toBe("Long first line\nA second paragraph with exact spacing.\nFinal paragraph"));
  expect(writes.filter(write => write.updates)).toHaveLength(1);
});

it.each([
  ["en", "Shift+Enter for a new line · Esc to cancel", "Ctrl ↵ Done"],
  ["zh-Hans", "Shift+Enter 换行 · Esc 取消", "Ctrl ↵ 完成"],
] as const)("shows the long-text editor footer in %s and Esc cancels without writing", async (locale, hint, done) => {
  chooseLocale(locale);
  const user = userEvent.setup();
  const original = "Line one\nLine two";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: original } }]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Enter}");
  const editor = await screen.findByRole("textbox", { name: "Name" });
  const panel = editor.closest("[role=dialog]") as HTMLElement;
  expect(within(panel).getByText(hint)).toBeTruthy();
  expect(panel.textContent).toContain(done);
  await user.type(editor, " changed");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull());
  expect(rows[0].values.name).toBe(original);
  expect(writes.filter(write => write.updates)).toHaveLength(0);
});

it.each([
  ["en", "No rows yet. Press Shift+Enter or click + Add record to add the first one."],
  ["zh-Hans", "还没有行。按 Shift+Enter 或点“添加记录”添加第一行。"],
] as const)("explains how to add the first row of an empty table in %s", async (locale, sentence) => {
  chooseLocale(locale);
  setup([]);
  expect(await screen.findByText(sentence)).toBeTruthy();
});

it("offers a first row in an empty table and edits its title from the grid", async () => {
  const user = userEvent.setup();
  const { rows } = setup([]);
  expect(await screen.findByText("No rows yet. Press Shift+Enter or click + Add record to add the first one.")).toBeTruthy();
  expect(screen.getByText(countLabel("0"))).toBeTruthy();
  const blank = screen.getByRole("gridcell", { name: "Name" });
  await user.click(blank);
  await user.keyboard("{Shift>}{Enter}{/Shift}");
  const editor = await screen.findByRole("textbox", { name: "Name" });
  expect(document.activeElement).toBe(editor);
  await waitFor(() => expect(rows).toHaveLength(1));
  expect(rows[0].values).toEqual({});
  await user.keyboard("First{Enter}");
  await waitFor(() => expect(rows.map(row => row.values.name)).toEqual(["First"]));
});

it("creates and selects an option in one guarded row write", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", tags: ["opt_pilot"] } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("Review{Enter}");
  await waitFor(() => expect(rows[0].values.status).toBe("opt_review"));
  const cellWrite = writes.find(body => body.updates);
  expect(cellWrite?.createOptions).toBe(true);
  expect(cellWrite?.updates?.[0].set).toEqual({ status: "Review" });
  expect(rows[0].values.status).toBe("opt_review");
});

it("shows one proposed option name and lets a user remove a current single selection", async () => {
  const user = userEvent.setup();
  const { rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_priority" } }], false, undefined, withOptions);
  await user.click(await within(await screen.findByRole("grid")).findByText("Priority"));
  await user.keyboard("{Enter}New");
  const option = await screen.findByRole("option", { name: "Create “New”" });
  expect(option.textContent?.match(/New/g)).toHaveLength(1);
  await user.click(screen.getByRole("button", { name: "Remove Priority" }));
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await waitFor(() => expect(rows[0].values.status).toBeUndefined());
});

it("commits multi-select toggles once on Escape using option IDs", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", tags: ["opt_pilot"] } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Tags · r1" }));
  await user.keyboard("{Enter}");
  expect(screen.queryByText("opt_pilot", { exact: true })).toBeNull();
  await user.keyboard("ent{Enter}{Escape}");
  await waitFor(() => expect(rows[0].values.tags).toEqual(["opt_pilot", "opt_enterprise"]));
  const cellWrites = writes.filter(body => body.updates);
  expect(cellWrites).toHaveLength(1);
  expect(cellWrites[0].updates?.[0].set).toEqual({ tags: ["opt_pilot", "opt_enterprise"] });
});

it("previews row use before deleting an option and removes it from those values", async () => {
  const user = userEvent.setup();
  const initial = Array.from({ length: 12 }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Task ${index + 1}`, status: "opt_priority" } }));
  const { rows, writes, table } = setup(initial, false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Priority" }));
  await user.click(await screen.findByRole("button", { name: wt("DeleteOption") }));
  expect(await screen.findByText("12 rows use Priority. Removing it will remove it from those cells.")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.every(row => row.values.status === undefined)).toBe(true));
  expect(writes.some(body => body.preview && body.optionOps?.[0].op === "remove")).toBe(true);
  expect(writes.some(body => !body.preview && body.force && body.ifTableMatch === table.tableETag && body.optionOps?.[0].op === "remove")).toBe(true);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

it("recolors an option by ID so every matching chip uses its new semantic color", async () => {
  const user = userEvent.setup();
  const { writes } = setup([
    { rowID: "r1", etag: "e1", values: { name: "One", status: "opt_pilot" } },
    { rowID: "r2", etag: "e2", values: { name: "Two", status: "opt_pilot" } },
  ], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Pilot" }));
  await user.click(await screen.findByRole("button", { name: "Green" }));
  await waitFor(() => expect(within(screen.getByRole("grid")).getAllByText("Pilot").filter(chip => chip.className.includes("bg-option-5-bg"))).toHaveLength(2));
  expect(writes.some(body => body.optionOps?.[0].op === "patch" && body.optionOps[0].id === "opt_pilot" && body.optionOps[0].color === "green")).toBe(true);
});

it("renames and recolors only the option opened in the side menu", async () => {
  const user = userEvent.setup();
  const { table, rows, writes } = setup([
    { rowID: "r1", etag: "e1", values: { name: "One", status: "opt_pilot" } },
    { rowID: "r2", etag: "e2", values: { name: "Two", status: "opt_enterprise" } },
  ], false, undefined, withOptions);
  const field = table.fields.find(value => value.id === "status")!;
  const otherOptions = structuredClone(field.config.options!.filter(option => option.id !== "opt_pilot"));
  const title = await within(await screen.findByRole("grid")).findByText("Pilot");
  await user.click(title);
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Pilot" }));
  const side = within(await screen.findByRole("dialog", { name: "Option actions Pilot" }));
  expect(side.getAllByRole("button").map(button => button.textContent)).toEqual(["Delete option…", "Auto", "Gray", "Brown", "Orange", "Yellow", "Green", "Blue", "Purple", "Pink", "Red"]);
  const name = side.getByRole("textbox", { name: "Rename Pilot" });
  await user.clear(name);
  await user.type(name, "Trial{Enter}");
  await waitFor(() => expect(field.config.options!.find(option => option.id === "opt_pilot")?.name).toBe("Trial"));
  if (!screen.queryByRole("button", { name: "Green" })) await user.click(await screen.findByRole("button", { name: "Option actions Trial" }));
  await user.click(await screen.findByRole("button", { name: "Green" }));
  await waitFor(() => expect(field.config.options!.find(option => option.id === "opt_pilot")).toEqual({ id: "opt_pilot", name: "Trial", color: "green" }));
  expect(field.config.options!.filter(option => option.id !== "opt_pilot")).toEqual(otherOptions);
  expect(rows.map(row => row.values.status)).toEqual(["opt_pilot", "opt_enterprise"]);
  expect(writes.flatMap(write => write.optionOps ?? [])).toEqual([{ op: "patch", id: "opt_pilot", name: "Trial" }, { op: "patch", id: "opt_pilot", color: "green" }]);
});

it("renames and drags options by stable ID", async () => {
  const user = userEvent.setup();
  const { writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_pilot" } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Pilot" }));
  const name = screen.getByRole("textbox", { name: "Rename Pilot" });
  await user.clear(name);
  await user.type(name, "Trial");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(writes.some(body => body.optionOps?.[0].op === "patch" && body.optionOps[0].id === "opt_pilot" && body.optionOps[0].name === "Trial")).toBe(true));
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  const options = await screen.findByRole("listbox", { name: "Status" });
  const renamed = within(options).getByRole("option", { name: /Trial/ });
  const target = within(options).getByRole("option", { name: /Enterprise/ });
  fireEvent.dragStart(renamed);
  fireEvent.dragOver(target);
  fireEvent.drop(target);
  await waitFor(() => expect(writes.some(body => body.optionOps?.[0].op === "move" && body.optionOps[0].id === "opt_pilot" && body.optionOps[0].before === "opt_enterprise")).toBe(true));
});

it("searches past the first page of a large option list", async () => {
  const user = userEvent.setup();
  const optionsTable = (table: typeof tableFixture) => {
    withOptions(table);
    table.fields[1].config.options = Array.from({ length: 250 }, (_, index) => ({ id: `opt_${index}`, name: `Choice ${index}`, color: "default" }));
  };
  const { rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task" } }], false, undefined, optionsTable);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}Choice 220");
  expect(await screen.findByRole("option", { name: /Choice 220/ })).toBeTruthy();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[0].values.status).toBe("opt_220"));
});

it("refreshes a partial option dictionary before offering creation and selects its 101st existing ID", async () => {
  const user = userEvent.setup();
  const allOptions = Array.from({ length: 101 }, (_, index) => ({ id: `opt_${index + 1}`, name: `Choice ${index + 1}`, color: "blue" }));
  const { table, rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task" } }], false, undefined, definition => {
    withOptions(definition);
    definition.fields[1].config.options = allOptions.slice(0, 100);
    definition.fields[1].optionsPage = { offset: 0, total: 101, complete: false };
  });
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}Choice 101");
  const dictionaryStatus = screen.getByRole("status");
  expect(dictionaryStatus.textContent).toContain("101");
  expect(screen.queryByRole("option", { name: /Create.*Choice 101/ })).toBeNull();
  expect(writes).toEqual([]);
  const get = mockGet().getMockImplementation()!;
  mockGet().mockImplementation(async (path, options) => path === "/api/v1/workspace/tables/{id}" ? ok({
    ...table, fields: table.fields.map(field => field.id === "status" ? {
      ...field, config: { ...field.config, options: allOptions }, optionsPage: { offset: 0, total: 101, complete: true },
    } : field),
  }) : get(path, options));
  await user.click(within(dictionaryStatus).getByRole("button", { name: wt("More") }));
  const list = screen.getByRole("listbox", { name: "Status" });
  await user.click(await within(list).findByRole("button", { name: "Choice 101" }));
  expect(mockGet().mock.calls.filter(([path]) => path === "/api/v1/workspace/tables/{id}")).toHaveLength(2);
  await waitFor(() => expect(rows[0].values.status).toBe("opt_101"));
  expect(writes).toHaveLength(1);
  expect(writes[0].updates?.[0].set).toEqual({ status: "opt_101" });
  expect(writes[0]).not.toHaveProperty("createOptions");
});

it("refuses to duplicate an incomplete field dictionary, then duplicates all 101 names and colors without IDs", async () => {
  const user = userEvent.setup();
  const all = Array.from({ length: 101 }, (_, index) => ({ id: `opt_${index + 1}`, name: `Choice ${index + 1}`, color: "blue" }));
  const { table, fieldAdds, cache } = setup(undefined, false, undefined, definition => {
    withOptions(definition);
    definition.fields[1].config.options = all.slice(0, 100);
    definition.fields[1].optionsPage = { offset: 0, total: 101, complete: false };
  });
  const get = mockGet().getMockImplementation()!;
  let complete = false;
  mockGet().mockImplementation(async (path, options) => {
    if (path !== "/api/v1/workspace/tables/{id}" || !complete) return get(path, options);
    return ok({ ...table, fields: table.fields.map(field => field.id === "status" ? {
      ...field, config: { ...field.config, options: all }, optionsPage: { offset: 0, total: 101, complete: true },
    } : field) });
  });
  const duplicate = async () => {
    await user.click(await screen.findByRole("button", { name: `Status · ${wt("FieldSettings")}` }));
    await user.click(await screen.findByRole("menuitem", { name: wt("DuplicatePropertyMenu") }));
  };
  await duplicate();
  await screen.findByText(workspaceText("PartialOptions"));
  expect(fieldAdds).toEqual([]);
  complete = true;
  await act(async () => { await cache.invalidateQueries({ queryKey: ["table-core", "orders", "table"], exact: true }); });
  await duplicate();
  await waitFor(() => expect(fieldAdds).toHaveLength(1));
  const calls = vi.mocked(client.POST).mock.calls as unknown as [string, { body: { field?: { config: { options: unknown[] } } } }][];
  expect(calls.find(([path]) => path.endsWith("/fields"))?.[1].body.field?.config.options).toEqual(all.map(({ name, color }) => ({ name, color })));
});

it("previews removal of option 101 and respects blockers before sending only its ID", async () => {
  const user = userEvent.setup();
  const { table, writes, rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_101" } }], false, undefined, definition => {
    withOptions(definition);
    definition.fields[1].config.options = Array.from({ length: 101 }, (_, index) => ({ id: `opt_${index + 1}`, name: `Choice ${index + 1}`, color: "blue" }));
  });
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  let blocked = true;
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    const body = options.body as Record<string, unknown>;
    if (blocked && body.preview) return ok({ ...changeImpact(table, 1, "status", "removeOption"), blockers: [{ code: "invalid_config", message: "Option cannot be removed" }] });
    return patch(path, options);
  });
  const open = async () => {
    await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
    await user.keyboard("{Enter}Choice 101");
    await user.click(await screen.findByRole("button", { name: `${wt("OptionActions")} Choice 101` }));
    await user.click(await screen.findByRole("button", { name: wt("DeleteOption") }));
  };
  await open();
  await screen.findByText(wt("PropertyChangeBlocked"));
  expect(screen.getByRole("button", { name: wt("Delete") })).toHaveProperty("disabled", true);
  expect(writes).toEqual([]);
  await user.click(screen.getByRole("button", { name: wt("Cancel") }));
  blocked = false;
  await open();
  await user.click(await screen.findByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows[0].values.status).toBeUndefined());
  expect(writes.filter(body => !body.preview)[0]).toMatchObject({ force: true, optionOps: [{ op: "remove", id: "opt_101" }] });
  expect(writes[0]).not.toHaveProperty("config");
});

it("composes IME text into the active editor and commits it", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r2" });
  fireEvent.click(title);
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  fireEvent.compositionStart(proxy);
  fireEvent.compositionEnd(proxy, { data: "沙丘" });
  expect((screen.getByRole("textbox", { name: "Name" }) as HTMLInputElement).value).toBe("沙丘");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("沙丘"));
});

it("refetches a changed row without replacing another row's pending draft", async () => {
  const user = userEvent.setup();
  const { rows, cache } = setup();
  let finish!: (result: never) => void;
  vi.spyOn(client, "PATCH").mockImplementation(() => new Promise(resolve => { finish = resolve as typeof finish; }) as never);
  const title = await screen.findByRole("gridcell", { name: "Name · r3" });
  await user.click(title);
  await user.keyboard("My draft{Enter}");
  expect(finish).toBeTypeOf("function");

  rows[0].values.name = "Changed elsewhere";
  await refreshRows(cache);
  await waitFor(() => expect(screen.getByRole("gridcell", { name: "Name · r1" }).querySelector("[data-cell-value]")?.textContent).toBe("Changed elsewhere"));
  expect(title.querySelector("[data-cell-value]")?.textContent).toBe("My draft");
  finish(ok({ status: "committed", items: [] }));
});

it("does not move a fresh editor back to a rejected write after a row refresh", async () => {
  const user = userEvent.setup();
  const { rows, writes, cache } = setup();
  let finish!: (receipt: never) => void;
  vi.mocked(client.PATCH).mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }));
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("First draft{Enter}");
  rows[1].values.name = "Refreshed peer";
  await refreshRows(cache);
  const peer = await screen.findByRole("gridcell", { name: "Name · r2" });
  await within(peer).findByText("Refreshed peer");
  await user.click(peer);
  await user.keyboard("Current draft");
  await act(async () => finish(ok({ status: "failed", items: [], error: { code: "invalid_value", message: "First edit was refused" } })));
  expect((within(peer).getByRole("textbox", { name: "Name" }) as HTMLInputElement).value).toBe("Current draft");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("Current draft"));
  expect(writes[0].updates).toEqual([{ row: "r2", set: { name: "Current draft" }, expect: { name: "Refreshed peer" } }]);
});

it("clears a keyboard-selected rectangle in one guarded write", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowRight}{ArrowDown}{/Shift}{Delete}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toMatchObject([
    { row: "r1", unset: ["name", "amount"], expect: { name: "Dune", amount: 15 } },
    { row: "r2", unset: ["name", "amount"], expect: { name: "", amount: 3 } },
  ]);
  expect(rows[0].values).toEqual({ score: 0.5 });
});

it("opens row details from the title and the same row menu from keyboard and mouse", async () => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  setup([
    { rowID: "r1", etag: "e1", values: { name: "星澜科技 001", amount: 15 } },
    { rowID: "r2", etag: "e2", values: { name: "Northwind Studio 002", amount: 3 } },
  ], false, openRow);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard(" ");
  const peek = await screen.findByRole("region", { name: wt("Details") });
  expect(within(peek).getByRole("button", { name: "星澜科技 001" })).toBeTruthy();
  expect(within(peek).getByText("Amount")).toBeTruthy();
  expect(within(peek).queryByRole("button", { name: /save/i })).toBeNull();
  await user.keyboard("{Meta>}{ArrowDown}{/Meta}");
  expect(await within(peek).findByRole("button", { name: "Northwind Studio 002" })).toBeTruthy();
  expect(within(peek).queryByRole("button", { name: "星澜科技 001" })).toBeNull();
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());
  expect(screen.getByRole("gridcell", { name: "Name · r2" }).getAttribute("aria-selected")).toBe("true");
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("textbox", { name: wt("TableSelectionProxy") })));
  await user.keyboard(" ");
  await screen.findByRole("region", { name: wt("Details") });
  await user.click(screen.getByRole("button", { name: wt("FullPage") }));
  expect(openRow).toHaveBeenCalledWith("r2");
  await user.click(title);
  await user.keyboard("{Shift>}{F10}{/Shift}");
  expect(await screen.findByRole("menuitem", { name: wt("Below") })).toBeTruthy();
  await user.keyboard("{Escape}");
  fireEvent.contextMenu(title);
  expect(await screen.findByRole("menuitem", { name: wt("Below") })).toBeTruthy();
});

it("saves a late-row number with the exact original token after a peek refresh", async () => {
  const user = userEvent.setup();
  const rawNumber = (source: string) => (JSON as JSON & { rawJSON: (text: string) => unknown }).rawJSON(source);
  const { rows } = setup([
    { rowID: "first", etag: "e1", values: { name: "First row", amount: 1000, score: 0.1 } },
    { rowID: "late", etag: "e2", values: { name: "Late row", amount: rawNumber("12345678901234567889"), score: 0.1 } },
  ], false, undefined, undefined, false, undefined, 1);
  const amount = await screen.findByRole("gridcell", { name: "Amount · first" });
  await within(amount).findByText("1,000");
  const title = await screen.findByRole("gridcell", { name: "Name · late" });
  await within(title).findByText("Late row");
  await user.click(title);
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name: "12345678901234567889" });

  rows[1] = { ...rows[1], etag: "e3", values: { ...rows[1].values, amount: rawNumber("12345678901234567890") } };
  await act(async () => { focusManager.setFocused(false); focusManager.setFocused(true); });
  await user.click(await peek.findByRole("button", { name: "12345678901234567890" }));
  const editor = peek.getByRole<HTMLInputElement>("textbox", { name: "Amount" });
  expect(editor.value).toBe("12345678901234567890");
  const outgoing: string[] = [];
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: unknown) => {
    const body = (options as { body: { updates: unknown[] } }).body;
    outgoing.push(JSON.stringify(body.updates));
    return patch(path, options);
  });
  await user.clear(editor);
  await user.type(editor, "0.1{Enter}");
  await waitFor(() => expect(outgoing).toEqual(['[{"row":"late","set":{"amount":0.1},"expect":{"amount":12345678901234567890}}]']));
  expect(rows[1].values.amount).toBe(0.1);
});

it("copies the visible row as one TSV line from its row menu", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(within(title.closest("tr")!).getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("CopyRow") }));
  expect(await navigator.clipboard.readText()).toBe("Dune\t15\t0.5");
  expect(rows).toHaveLength(3);
});

it("duplicates a row immediately below with the visible values", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(within(title.closest("tr")!).getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Duplicate") }));
  await waitFor(() => expect(rows).toHaveLength(4));
  expect(rows[1].values).toEqual({ name: "Dune", amount: 15, score: 0.5 });
});

it("confirms and deletes one row through the guarded delete request", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(within(title.closest("tr")!).getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  expect(await screen.findByRole("dialog")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r2", "r3"]));
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }]]);
});

it("does not delete a row whose version changes while the confirmation is open", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  await screen.findByText("Dune");
  await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  const confirm = within(await screen.findByRole("dialog"));
  expect(confirm.getByText("Dune · r1")).toBeTruthy();
  rows[0] = { rowID: "r1", etag: "new-version", values: { name: "Remote edit" } };
  await user.click(confirm.getByRole("button", { name: wt("Delete") }));
  expect(await confirm.findByText(wt("ChangedWhileConfirming"))).toBeTruthy();
  expect(confirm.getByText("Remote edit · r1")).toBeTruthy();
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }]]);
  expect(rows[0].values.name).toBe("Remote edit");
});

it("refuses deleting a range with an unresolved cell without moving the selection", async () => {
  const user = userEvent.setup();
  const { rows, deletions, writes, failNext } = setup();
  failNext(new TypeError("offline"));
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{F2}{Control>}a{/Control}Changed{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(screen.getByRole("gridcell", { name: "Amount · r1" }));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}{Shift>}{F10}{/Shift}");
  const deleteRows = formatMessage(wt("DeleteRows"), { count: 2 });
  await user.click(await screen.findByRole("menuitem", { name: deleteRows }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  expect((await screen.findByRole("alert")).textContent).toContain(`${wt("Row")} 1 · Name: ${wt("RangeWriteBlocked")}`);
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  await waitFor(() => expect(document.activeElement).toBe(proxy));
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3"]);
  expect(deletions).toEqual([]);
  expect(writes).toHaveLength(1);
  expect(proxy.getAttribute("aria-activedescendant")).toBe("table-cell-r2-amount");
  expect(screen.getByRole("gridcell", { name: "Amount · r2" }).getAttribute("aria-selected")).toBe("true");
  for (const row of ["r1", "r2"]) expect(screen.getByRole("gridcell", { name: `Amount · ${row}` }).getAttribute("aria-description")).toBe(wt("RangeSelected"));
  expect(screen.queryByRole("button", { name: deleteRows })).toBeNull();
});

it.each(["dots", "right-click", "keyboard"])("deletes the same range once from the %s row menu", async method => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  if (method === "dots") await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r2` }));
  if (method === "right-click") fireEvent.contextMenu(screen.getByRole("gridcell", { name: "Name · r2" }));
  if (method === "keyboard") await user.keyboard("{Shift>}{F10}{/Shift}");
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 2 }) }));
  expect(screen.getAllByRole("dialog")).toHaveLength(1);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r3"]));
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }, { row: "r2", etag: "e2" }]]);
});

it("opens the keyboard row menu and explains the 100-row limit with the range end unmounted", async () => {
  const user = userEvent.setup();
  const { deletions } = setup(Array.from({ length: 101 }, (_, index) => ({ rowID: `r${index}`, etag: "e1", values: { name: `Order ${index}` } })));
  await screen.findByText("Order 0");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  for (let step = 0; step < 30 && document.activeElement !== proxy; step++) await user.tab();
  expect(document.activeElement).toBe(proxy);
  await user.keyboard("{ArrowDown}{Meta>}a{/Meta}");
  expect(screen.queryByRole("gridcell", { name: "Name · r100" })).toBeNull();
  await user.keyboard("{Shift>}{F10}{/Shift}");
  const menu = await screen.findByRole("menu");
  expect(within(menu).getByText(`101 ${wt("SelectionLimit")}`)).toBeTruthy();
  expect(within(menu).getByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 101 }) }).getAttribute("aria-disabled")).toBe("true");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(deletions).toEqual([]);
});

it.each(["retry", "check"])("recovers the original bulk deletion from the grid after the targets disappear (%s)", async action => {
  const user = userEvent.setup();
  const { rows, cache, receiptLookups } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Dune" } },
    { rowID: "r2", etag: "e2", values: { name: "Arrival" } },
    { rowID: "r3", etag: "e3", values: { name: "Later" } },
  ]);
  const post = vi.mocked(client.POST).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  const sent: unknown[] = [];
  const keys: string[] = [];
  vi.mocked(client.POST).mockImplementation(async (path: string, options: { body: unknown; headers: Record<string, string> }) => {
    if (!path.endsWith("/rows/delete")) return post(path, options);
    sent.push(options.body);
    keys.push(options.headers["Idempotency-Key"]);
    if (sent.length === 1) { rows.splice(0, 2); throw new TypeError("lost reply"); }
    return ok({ status: "committed", requestID: keys[0], items: [] });
  });
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  const title = formatMessage(wt("DeleteRows"), { count: 2 });
  expect(screen.queryByRole("button", { name: title })).toBeNull();
  await user.keyboard("{Shift>}{F10}{/Shift}");
  await user.click(await screen.findByRole("menuitem", { name: title }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: "Name · r1" })).toBeNull());
  const status = await screen.findByRole("alert");
  expect(status.textContent).toContain("Delete 2 rows?");
  expect(within(status).getAllByRole("listitem").map(item => item.textContent)).toEqual(["Dune · r1", "Arrival · r2"]);
  if (action === "retry") {
    await user.click(within(status).getByRole("button", { name: wt("Retry") }));
    const dialog = await screen.findByRole("dialog", { name: "Delete 2 rows?" });
    expect(within(dialog).getAllByRole("listitem").map(item => item.textContent)).toEqual(["Dune · r1", "Arrival · r2"]);
    await user.click(within(dialog).getByRole("button", { name: wt("Delete") }));
    expect(keys).toEqual([keys[0], keys[0]]);
    expect(sent).toEqual(Array(2).fill({ rows: [{ row: "r1", etag: "e1" }, { row: "r2", etag: "e2" }] }));
  } else {
    await user.click(within(status).getByRole("button", { name: wt("CheckReceipt") }));
    expect(receiptLookups).toEqual(keys);
    expect(sent).toHaveLength(1);
  }
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
});

it.each(["fill", "paste", "delete"])("requires reselection before %s when a peer row enters a range", async action => {
  const user = userEvent.setup();
  const { rows, cache, writes, deletions } = setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  rows.splice(1, 0, { rowID: "peer", etag: "peer1", values: { name: "Peer value" } });
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await screen.findByText("Peer value");
  if (action === "fill") await user.keyboard("{Control>}d{/Control}");
  if (action === "paste") fireEvent.paste(document.activeElement!, { clipboardData: { getData: () => "Pasted" } });
  if (action === "delete" && screen.queryByRole("button", { name: formatMessage(wt("DeleteRows"), { count: 3 }) })) {
    await user.click(screen.getByRole("button", { name: formatMessage(wt("DeleteRows"), { count: 3 }) }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  }
  expect(writes).toEqual([]);
  expect(deletions).toEqual([]);
  expect((await screen.findByRole("alert")).textContent).toContain(wt("ChooseAgain"));
});

it("sends CAS for the equal cell as well as the changed cell in a two-cell paste", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  await user.click(await screen.findByText("Dune"));
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  rows[0].values.name = "Peer edit";
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    const body = JSON.parse(JSON.stringify(options.body)) as typeof writes[number];
    if (body.updates?.[0].expect?.name === "Dune") {
      writes.push(body);
      return ok({ status: "failed", items: [], error: { code: "cell_conflict", current: { name: "Peer edit" } } });
    }
    return patch(path, options);
  });
  fireEvent.paste(document.activeElement!, { clipboardData: { getData: () => "Dune\t16" } });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toEqual([{ row: "r1", expect: { name: "Dune", amount: 15 }, set: { amount: 16 } }]);
  expect(rows[0].values).toMatchObject({ name: "Peer edit", amount: 15 });
});

it.each(["layout", "definition"])("lists destructive paste losses and invalidates the confirmation when %s changes", async change => {
  const user = userEvent.setup();
  const { cache, table, writes, rows } = setup();
  await user.click(await screen.findByText("Dune"));
  fireEvent.paste(document.activeElement!, { clipboardData: { getData: () => '""' } });
  const dialog = await screen.findByRole("dialog", { name: wt("PasteLosses") });
  expect(dialog.textContent).toContain('Dune · r1 · Name: "Dune" → ""');
  if (change === "layout") {
    table.defaultView.view.hidden = ["amount"];
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
  } else table.definitionETag = "d2";
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await waitFor(() => expect(screen.getByRole("button", { name: wt("Paste") })).toHaveProperty("disabled", true));
  expect(screen.getByRole("dialog", { name: wt("PasteLosses") }).textContent).toContain(wt("ChooseAgain"));
  expect(writes).toEqual([]);
  expect(rows[0].values.name).toBe("Dune");
});

it("cancels or confirms text, numeric and explicit-null paste losses as one rectangle", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup(undefined, false, undefined, table => {
    Object.assign(table.fields[2], { name: "Stage", kind: "select", config: { options: [] } });
  });
  rows[0].values.score = null;
  rows[1].values = { name: "" };
  const name = await screen.findByText("Dune");
  await user.click(name);
  const paste = () => fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "\t\t\n\t\t" } });
  paste();
  const dialog = await screen.findByRole("dialog", { name: wt("PasteLosses") });
  expect(within(dialog).getAllByRole("listitem").map(item => item.textContent)).toEqual([
    'Dune · r1 · Name: "Dune" → ""', `Dune · r1 · Amount: 15 → ${workspaceText("NotSet")}`, `Dune · r1 · Stage: null → ${workspaceText("NotSet")}`,
  ]);
  await user.click(within(dialog).getByRole("button", { name: wt("Cancel") }));
  expect(rows[0].values.score).toBeNull();
  expect(writes).toEqual([]);
  paste();
  await user.click(within(await screen.findByRole("dialog", { name: wt("PasteLosses") })).getByRole("button", { name: wt("Paste") }));
  expect(writes).toHaveLength(1);
  expect(writes[0].updates).toEqual([
    { row: "r1", set: { name: "" }, unset: ["amount", "score"], expect: { name: "Dune", amount: 15, score: null } },
    { row: "r2", set: { name: "" }, expect: { name: "" }, expectMissing: ["amount", "score"] },
  ]);
  expect(rows[0].values).toEqual({ name: "" });
});

it("shows the pending Insert above row above the source and sends before", async () => {
  const user = userEvent.setup();
  const { insertStarted, releaseInsert } = setup(undefined, true);
  const title = await screen.findByText("Dune");
  fireEvent.contextMenu(title);
  await user.click(await screen.findByRole("menuitem", { name: wt("Above") }));
  await waitFor(() => expect(insertStarted()).toBe(true));
  expect(within(screen.getAllByRole("row")[1]).getByRole("textbox", { name: "Name" })).toBe(screen.getByRole("textbox", { name: "Name" }));
  const sent = vi.mocked(client.POST).mock.calls as unknown as [string, { body: unknown }][];
  expect(sent.find(([path]) => path.endsWith("/{id}/rows"))?.[1].body).toMatchObject({ position: { before: "r1" } });
  await act(async () => { releaseInsert(); });
});

it.each(["failed receipt", "lost reply"])("handles Duplicate %s without inserting an extra row", async error => {
  const user = userEvent.setup();
  const { rows } = setup();
  const post = vi.mocked(client.POST).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  const sent: { key: string; body: unknown }[] = [];
  vi.mocked(client.POST).mockImplementation(async (path: string, options: { body: unknown; headers: Record<string, string> }) => {
    if (!path.endsWith("/{id}/rows")) return post(path, options);
    const key = options.headers["Idempotency-Key"];
    const previous = sent.find(item => item.key === key);
    sent.push({ key, body: options.body });
    if (error === "failed receipt") return ok({ status: "failed", requestID: key, items: [], error: { code: "schema_changed", message: "Starting definition has changed" } });
    if (previous) return ok({ status: "committed", requestID: key, items: [{ rowID: "r-new" }] });
    if (sent.length > 1) {
      rows.splice(1, 0, { ...rows[0], rowID: "extra-copy" });
      return ok({ status: "committed", requestID: key, items: [{ rowID: "extra-copy" }] });
    }
    await post(path, options);
    throw new TypeError("response lost");
  });
  fireEvent.contextMenu(await screen.findByText("Dune"));
  await user.click(await screen.findByRole("menuitem", { name: wt("Duplicate") }));
  const alert = await screen.findByRole("alert");
  if (error === "failed receipt") {
    expect(alert.textContent).toContain(errorsEnglish["workspace.schema_changed"]);
    act(() => { chooseLocale("zh-Hans"); });
    expect(alert.textContent).toContain(errorsChinese["workspace.schema_changed"]);
    expect(rows).toHaveLength(3);
    expect(sent).toHaveLength(1);
  } else {
    await user.click(within(alert).getByRole("button", { name: wt("Retry") }));
    await screen.findByRole("gridcell", { name: "Name · r-new" });
    expect(rows.map(row => row.rowID)).toEqual(["r1", "r-new", "r2", "r3"]);
    expect(sent).toEqual([sent[0], sent[0]]);
  }
});

it("does not resend an unresolved cell write when deleting a different row", async () => {
  const user = userEvent.setup();
  const { rows, deletions, writes, requestKeys, failNext } = setup();
  failNext(new TypeError("offline"));
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{F2}{Control>}a{/Control}Changed{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r2` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r1", "r3"]));
  expect(writes).toHaveLength(1);
  expect(requestKeys).toHaveLength(1);
  expect(deletions).toEqual([[{ row: "r2", etag: "e2" }]]);
});

it("deletes selected rows together in one guarded request via gutter selection", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  await screen.findByRole("gridcell", { name: "Name · r1" });
  const gutters = Array.from(document.querySelectorAll<HTMLElement>("[data-row-gutter]"));
  fireEvent.pointerDown(gutters[0], { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  fireEvent.pointerDown(gutters[1], { button: 0, buttons: 1, shiftKey: true, clientY: 78 });
  fireEvent.pointerUp(window, { button: 0, clientY: 78 });
  await user.click(screen.getByRole("button", { name: "Row actions r1" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 2 }) }));
  await user.click(screen.getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r3"]));
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }, { row: "r2", etag: "e2" }]]);
});

it("writes a peek select edit through the cell writer without a save action", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup(undefined, false, undefined, table => {
    table.fields = [table.fields[0], { ...table.fields[1], id: "industry", name: "Industry", kind: "select", config: { options: [{ id: "technology", name: "Technology", color: "default" }, { id: "finance", name: "Finance", color: "blue" }] } }, table.fields[2]];
    table.defaultView.view.fieldOrder = ["name", "industry", "score"];
  });
  for (const row of rows) delete row.values.amount;
  rows[0].values.industry = "technology";
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = await screen.findByRole("region", { name: wt("Details") });
  expect(within(peek).queryByRole("listbox")).toBeNull();
  await user.click(within(peek).getByRole("button", { name: "Technology" }));
  await user.keyboard("Finance{Enter}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toMatchObject([{ row: "r1", set: { industry: "finance" }, expect: { industry: "technology" } }]);
  await waitFor(() => expect(rows[0].values.industry).toBe("finance"));
  expect(await within(peek).findByRole("button", { name: "Finance" })).toBeTruthy();
  expect(screen.getByRole("gridcell", { name: "Industry · r1" }).textContent).toBe("Finance");
});

it("keeps the receipt value in the grid and peek when an older exact read completes", async () => {
  const user = userEvent.setup();
  const { returnNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard(" ");
  const peek = screen.getByRole("region", { name: wt("Details") });
  await within(peek).findByRole("button", { name: "Dune" });

  const read = holdNextPeekRead();
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await waitFor(() => expect(read.started()).toBe(true));

  returnNext({ status: "committed", items: [{ rowID: "r1", etag: "e4", values: { name: "Arrakis" } }] });
  await user.click(within(peek).getByRole("button", { name: "Dune" }));
  await user.keyboard("New title{Enter}");
  await within(peek).findByRole("button", { name: "Arrakis" });
  expect(title.querySelector("[data-cell-value]")?.textContent).toBe("Arrakis");

  vi.useFakeTimers();
  await act(async () => {
    read.release();
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(title.querySelector("[data-cell-value]")?.textContent).toBe("Arrakis");
  expect(within(peek).getByRole("button", { name: /^(Arrakis|Dune)$/ }).textContent).toBe("Arrakis");
});

it("refetches a cold peek after its first exact read is cancelled by a receipt", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  let releasePatch!: () => void;
  let patchStarted = false;
  const patchBarrier = new Promise<void>(resolve => { releasePatch = resolve; });
  const patch = vi.mocked(client.PATCH);
  const originalPatch = patch.getMockImplementation()!;
  patch.mockImplementation(async (...args) => {
    const response = await originalPatch(...args);
    patchStarted = true;
    await patchBarrier;
    return response;
  });
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard("New title{Enter}");
  await waitFor(() => expect(patchStarted).toBe(true));
  expect(rows[0].values.name).toBe("New title");

  const read = holdNextPeekRead();
  await user.click(within(title).getByRole("button", { name: wt("Open"), hidden: true }));
  const peek = await screen.findByRole("region", { name: wt("Details") });
  await waitFor(() => expect(read.started()).toBe(true));

  await act(async () => releasePatch());
  expect(await within(peek).findByRole("button", { name: "New title" })).toBeTruthy();
  expect(within(peek).getByText("Amount")).toBeTruthy();
  expect(within(peek).getByRole("button", { name: "15" })).toBeTruthy();
  await act(async () => read.release());
  expect(within(peek).getByRole("button", { name: "New title" })).toBeTruthy();
});

it("retries an unknown row deletion with the original idempotency key and ETag", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const endpoint = "/api/v1/workspace/tables/{id}/rows/delete";
  const deletionCalls: { path: string; options: unknown }[] = [];
  const remove = vi.fn().mockRejectedValueOnce(new Error("offline")).mockImplementationOnce(async () => {
    rows.shift();
    return ok({ status: "committed", items: [{ rowID: "r1", action: "delete" }] });
  });
  const post = vi.mocked(client.POST).getMockImplementation()!;
  vi.mocked(client.POST).mockImplementation((path, options) => {
    if (path !== endpoint) return (post as (path: string, options: unknown) => Promise<unknown>)(path, options) as never;
    deletionCalls.push({ path, options });
    return remove() as never;
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = screen.getByRole("region", { name: wt("Details") });
  await within(peek).findByRole("button", { name: "Dune" });
  await user.click(within(peek).getByRole("button", { name: wt("RowMenu") }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  const confirm = async () => user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: wt("DeleteSingleRow") }));
  await confirm();
  const unknown = await within(peek).findByRole("alert");
  expect(unknown.textContent).toContain(wt("DeleteRowUnknown"));
  await user.click(within(unknown).getByRole("button", { name: wt("Retry") }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: "Name · r1" })).toBeNull());

  expect(deletionCalls).toHaveLength(2);
  expect(deletionCalls[0]).toMatchObject({ path: endpoint, options: expect.objectContaining({
    params: { path: { id: gridNode.id } }, headers: { "Idempotency-Key": expect.stringMatching(/\S/) },
    body: { rows: [{ row: "r1", etag: "e1" }] },
  }) });
  expect(deletionCalls[1]).toEqual(deletionCalls[0]);
});

it("shows the stored row name literally in the row details delete confirmation", async () => {
  const user = userEvent.setup();
  const name = "A $& B $' C $$ D";
  setup([{ rowID: "r1", etag: "e1", values: { name } }]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name });
  await user.click(peek.getByRole("button", { name: wt("RowMenu") }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  const confirm = within(await screen.findByRole("alertdialog"));
  expect(confirm.getByRole("heading").textContent).toBe(`Delete “${name}”?`);
});

it("keeps the grid closed after dismissing an incompatible Exact until a compatible read", async () => {
  chooseLocale("zh-Hans");
  const user = userEvent.setup();
  const { table, rows } = setup();
  const post = mockPost().getMockImplementation()!;
  let incompatible = true;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { includeMeta?: boolean; fields: string[] };
    if (path.endsWith("/query") && body.includeMeta && incompatible) return ok({
      kind: "exact", tableID: table.id, definitionETag: "other-definition", fields: fieldHeaders(table, body.fields), items: [{ row: rows[0] }],
    });
    return post(path, options);
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  await screen.findByText(workspaceText("ReadMismatch"), { exact: false });
  await user.click(screen.getByRole("button", { name: wt("Close") }));
  expect(screen.getByRole("alert").textContent).toContain(workspaceText("ReadMismatch"));
  expect(screen.queryByRole("grid")).toBeNull();
  expect(screen.queryByRole("button", { name: wt("NewRow") })).toBeNull();
  expect(vi.mocked(client.PATCH)).not.toHaveBeenCalled();
  expect(mockPost().mock.calls.filter(([path]) => !path.endsWith("/query") && !path.endsWith("/window"))).toEqual([]);
  incompatible = false;
  await user.click(screen.getByRole("button", { name: wt("Retry") }));
  await user.click(await screen.findByRole("button", { name: wt("NewRow") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3", "r-new"]));
});

it("quarantines an unknown deletion across a mismatched view page but keeps its original receipt lookup", async () => {
  chooseLocale("zh-Hans");
  const user = userEvent.setup();
  const { table, rows, cache } = setup();
  const get = mockGet().getMockImplementation()!;
  const checked: string[] = [];
  mockGet().mockImplementation(async (path, options) => {
    if (path.endsWith("/{vid}")) return ok({ ...table.defaultView, isDefault: false, viewETag: "v1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up" } });
    if (path.endsWith("/writes/{requestID}")) {
      const { requestID } = (options as { params: { path: { requestID: string } } }).params.path;
      checked.push(requestID);
      return ok({ status: "failed", requestID, items: [], error: { message: "Original delete refused" } });
    }
    return get(path, options);
  });
  const post = mockPost().getMockImplementation()!;
  const deleteKeys: string[] = [];
  let incompatible = false;
  mockPost().mockImplementation(async (path, options) => {
    const { body, headers } = options as { body: { rows?: string[]; fields: string[]; view?: string }; headers: Record<string, string> };
    if (path.endsWith("/delete")) {
      deleteKeys.push(headers["Idempotency-Key"]);
      throw new TypeError("response lost");
    }
    if (body.view === "follow") return ok({
      kind: "rows", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields),
      viewID: "follow", viewETag: "v1", queryRev: "fq1", items: [{ rowID: "r3", etag: "e3", values: {} }], pagination: { has_more_before: false, has_more_after: false },
    });
    if (incompatible && !body.rows) return ok({
      kind: "rows", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields),
      viewID: "default", viewETag: "other-view-version", queryRev: "other-query-version", items: [], pagination: { has_more_before: false, has_more_after: false },
    });
    return post(path, options);
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  const unknown = () => screen.queryAllByRole("alert").find(alert => alert.textContent?.includes(wt("DeleteRowUnknown")));
  await waitFor(() => expect(unknown()).toBeTruthy());
  expect(within(unknown()!).getByRole("button", { name: wt("Retry") })).toBeTruthy();
  incompatible = true;
  await refreshRows(cache);
  await screen.findByText(workspaceText("ReadMismatch"), { exact: false });
  await waitFor(() => expect(within(unknown()!).queryByRole("button", { name: wt("Retry") })).toBeNull());
  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await screen.findByText("Later");
  expect(screen.getByRole("tab", { name: "Follow-up", selected: true })).toBeTruthy();
  expect(screen.queryByRole("gridcell", { name: "Name · r1" })).toBeNull();
  expect(screen.getByRole("gridcell", { name: "Name · r3" }).getAttribute("aria-selected")).toBe("false");
  expect(within(unknown()!).queryByRole("button", { name: wt("Retry") })).toBeNull();
  await user.click(within(unknown()!).getByRole("button", { name: wt("CheckReceipt") }));
  await waitFor(() => expect(unknown()).toBeUndefined());
  expect(await screen.findByText("Original delete refused")).toBeTruthy();
  expect(deleteKeys).toEqual([expect.any(String)]);
  expect(checked).toEqual(deleteKeys);
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3"]);
});

it("sets a hidden missing property to null from About this value", async () => {
  const user = userEvent.setup();
  const { writes, rows } = setup(undefined, false, undefined, table => {
    table.fields.push({ ...table.fields[0], id: "note", name: "Note" });
    table.defaultView.view.fieldOrder.push("note");
    table.defaultView.view.hidden = ["note"];
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const panel = await screen.findByRole("region", { name: wt("Details") });
  expect(within(panel).queryByText("Note", { exact: true })).toBeNull();
  await user.click(within(panel).getByRole("button", { name: wt("HiddenProperty") }));
  expect(within(panel).getByText("Note", { exact: true })).toBeTruthy();
  await user.click(within(panel).getByRole("button", { name: wt("RowMenu") }));
  await user.click(await screen.findByRole("menuitem", { name: wt("AboutValue") }));
  const about = await screen.findByRole("dialog", { name: wt("AboutValue") });
  await user.selectOptions(within(about).getByRole("combobox", { name: wt("Field") }), "note");
  expect(within(about).getByText(wt("MissingValue"))).toBeTruthy();
  await user.click(within(about).getByRole("button", { name: wt("SetNull") }));
  expect(await within(about).findByText(wt("ValueIsNull"))).toBeTruthy();
  await user.click(within(about).getByRole("button", { name: `${wt("Copy")} ${wt("PropertyID")}` }));
  expect(await navigator.clipboard.readText()).toBe("note");
  expect(writes[0].updates).toMatchObject([{ row: "r1", set: { note: null }, expectMissing: ["note"] }]);
  expect(rows[0].values.note).toBeNull();
});

it("keeps the first row's unresolved peek edit through another row's write and refocus, then retries its own request", async () => {
  const user = userEvent.setup();
  const { failNext, requestKeys, writes, rows } = setup();
  const createdAt = new Date().toISOString();
  rows[1].meta = { createdAt, createdBy: "local_admin", updatedAt: createdAt, updatedBy: "local_admin" };
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const panel = await screen.findByRole("region", { name: wt("Details") });
  expect(within(panel).getByRole("button", { name: wt("PreviousRow") }).querySelector("svg")?.getAttribute("class")).toContain("lucide-arrow-up");
  expect(within(panel).getByRole("button", { name: wt("NextRow") }).querySelector("svg")?.getAttribute("class")).toContain("lucide-arrow-down");
  expect(panel.querySelector("h3")).toBeNull();
  await user.click(within(panel).getByRole("button", { name: "Dune" }));
  failNext(new Error("offline"));
  await user.keyboard("{End} draft{Enter}");
  const failure = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(screen.getAllByRole("dialog", { name: wt("WriteStatus") })).toHaveLength(1);
  expect(within(failure).getByText(wt("UnknownCellWrite"))).toBeTruthy();
  await user.keyboard("{Escape}");
  await user.click(within(panel).getByRole("button", { name: wt("NextRow") }));
  const unnamedCaption = await within(panel).findByRole("heading", { level: 3 });
  expect(unnamedCaption.textContent).toMatch(/^Orders · Today \d{2}:\d{2}$/);
  expect(unnamedCaption.className).toContain("text-xs");
  expect(unnamedCaption.className).toContain("text-muted-foreground");
  await user.click(await within(panel).findByRole("button", { name: wt("Untitled") }));
  await user.keyboard("Other row{Enter}");
  expect(await within(panel).findByRole("button", { name: "Other row" })).toBeTruthy();
  rows[0].values.name = "Readback without receipt";
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await user.click(within(panel).getByRole("button", { name: wt("PreviousRow") }));
  await user.click(await within(panel).findByRole("button", { name: "Dune draft" }));
  await user.click(within(await screen.findByRole("dialog", { name: wt("WriteStatus") })).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Dune draft"));
  expect(requestKeys).toHaveLength(3);
  expect(requestKeys[2]).toBe(requestKeys[0]);
  expect(requestKeys[2]).not.toBe(requestKeys[1]);
  expect(writes[2]).toEqual(writes[0]);
});

it("keeps the same pending write through peek row buttons, closing and the grid while its receipt is checked", async () => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys } = setup();
  let loseWrite!: () => void;
  vi.mocked(client.PATCH).mockImplementationOnce(() => new Promise((_resolve, reject) => {
    loseWrite = () => reject(new TypeError("write response lost"));
  }));
  const get = mockGet().getMockImplementation()!;
  let loseCheck!: () => void;
  const checked: string[] = [];
  mockGet().mockImplementation((path, options) => {
    if (!path.endsWith("/writes/{requestID}")) return get(path, options);
    checked.push((options as { params: { path: { requestID: string } } }).params.path.requestID);
    return new Promise((_resolve, reject) => { loseCheck = () => reject(new TypeError("receipt response lost")); });
  });
  const patch = vi.mocked(client.PATCH);
  const peek = () => within(screen.getByRole("region", { name: wt("Details") }));
  const reopen = async () => {
    await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
    await user.keyboard(" ");
  };
  await reopen();
  await user.click(await peek().findByRole("button", { name: "Dune" }));
  await user.keyboard(" draft{Enter}");
  expect(loseWrite).toBeTypeOf("function");
  await user.click(peek().getByRole("button", { name: wt("NextRow") }));
  await peek().findByRole("button", { name: wt("Untitled") });
  await user.click(peek().getByRole("button", { name: wt("PreviousRow") }));
  await peek().findByRole("button", { name: "Dune draft" });
  await act(async () => loseWrite());
  await user.click(peek().getByRole("button", { name: "Dune draft" }));
  const recovery = () => within(screen.getByRole("dialog", { name: wt("WriteStatus") }));
  await user.click(recovery().getByRole("button", { name: wt("CheckResult") }));
  expect(loseCheck).toBeTypeOf("function");
  await user.keyboard("{Escape}");
  await user.click(peek().getByRole("button", { name: wt("Close") }));
  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("Peer draft");
  await act(async () => loseCheck());
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveProperty("value", "Peer draft");
  await user.keyboard("{Escape}");
  expect(patch).toHaveBeenCalledTimes(1);
  expect(checked).toEqual([(patch.mock.calls[0][1] as { headers: Record<string, string> }).headers["Idempotency-Key"]]);
  await reopen();
  await user.click(await peek().findByRole("button", { name: "Dune draft" }));
  await user.click(recovery().getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Dune draft"));
  expect(requestKeys).toEqual(checked);
  expect(writes[0].updates).toEqual([{ row: "r1", set: { name: "Dune draft" }, expect: { name: "Dune" } }]);
});

it("moves to grid edges and pages, while edit arrows move the caret", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const active = () => screen.getAllByRole("gridcell").find(cell => cell.getAttribute("aria-selected") === "true")?.getAttribute("aria-label");
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  for (const [key, label] of [["{End}", "Score · r1"], ["{Home}", "Name · r1"], ["{Control>}{ArrowDown}{/Control}", "Name · r3"],
    ["{PageUp}", "Name · r2"], ["{Control>}{End}{/Control}", "Score · r3"], ["{Control>}{Home}{/Control}", "Name · r1"]]) {
    await user.keyboard(key);
    expect(active()).toBe(label);
  }
  await user.keyboard("{F2}{ArrowLeft}X{Control>}{Enter}{/Control}");
  await waitFor(() => expect(rows[0].values.name).toBe("DunXe"));
  expect(active()).toBe("Name · r1");
});

it("copies a selected range as TSV and cuts it in one guarded write", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowRight}{/Shift}{Control>}c{/Control}");
  expect(await navigator.clipboard.readText()).toBe("Dune\t15");
  expect(writes).toHaveLength(0);
  await user.keyboard("{Control>}x{/Control}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(await navigator.clipboard.readText()).toBe("Dune\t15");
  expect(rows[0].values).toEqual({ score: 0.5 });
});

it("resizes a column with one view write on pointer release and stops following the pointer after release", async () => {
  const { table, writes } = setup(undefined, false, undefined, current => { current.defaultView.view.widths = { amount: 150 }; });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const width = this.tagName === "TH" && this.dataset.field === "amount" ? 150.328125 : 800;
    return { width, height: 34, top: 0, left: 0, right: width, bottom: 34, x: 0, y: 0, toJSON: () => ({}) };
  });
  const grid = await screen.findByRole("grid");
  const handle = within(grid.querySelector<HTMLElement>('th[data-field="amount"]')!).getByRole("separator", { name: wt("ResizeColumn") });
  fireEvent.pointerDown(handle, { clientX: 0, button: 0, buttons: 1, pointerId: 1 });
  fireEvent.pointerMove(window, { clientX: 70, buttons: 1, pointerId: 1 });
  expect(screen.getByTestId("column-resize-guide")).toBeTruthy();
  expect(writes).toHaveLength(0);
  fireEvent.pointerUp(window, { clientX: 70, pointerId: 1 });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  expect(writes[0].widths).toEqual({ amount: 220 });
  expect(table.defaultView.view.widths.amount).toBe(220);
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("220px");

  fireEvent.pointerMove(window, { clientX: 200, buttons: 0, pointerId: 1 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("220px");
  expect(writes).toHaveLength(1);
});

it("does not resize on single click or sub-3px jitter and ends cleanly on pointercancel/blur", async () => {
  const { writes } = setup(undefined, false, undefined, current => { current.defaultView.view.widths = { amount: 150 }; });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const width = this.tagName === "TH" && this.dataset.field === "amount" ? 150 : 800;
    return { width, height: 34, top: 0, left: 0, right: width, bottom: 34, x: 0, y: 0, toJSON: () => ({}) };
  });
  const grid = await screen.findByRole("grid");
  const handle = within(grid.querySelector<HTMLElement>('th[data-field="amount"]')!).getByRole("separator", { name: wt("ResizeColumn") });

  fireEvent.pointerDown(handle, { clientX: 100, button: 2, buttons: 2, pointerId: 1 });
  fireEvent.pointerMove(window, { clientX: 200, buttons: 2, pointerId: 1 });
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("150px");

  fireEvent.pointerDown(handle, { clientX: 100, button: 0, buttons: 1, pointerId: 2 });
  fireEvent.pointerMove(window, { clientX: 102, buttons: 1, pointerId: 2 });
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  fireEvent.pointerUp(window, { clientX: 102, pointerId: 2 });
  fireEvent.pointerMove(window, { clientX: 260, buttons: 0, pointerId: 2 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("150px");
  expect(writes).toHaveLength(0);

  fireEvent.pointerDown(handle, { clientX: 100, button: 0, buttons: 1, pointerId: 3 });
  fireEvent.pointerMove(window, { clientX: 140, buttons: 1, pointerId: 3 });
  expect(screen.getByTestId("column-resize-guide")).toBeTruthy();
  fireEvent.pointerCancel(window, { pointerId: 3 });
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].widths).toEqual({ amount: 190 });
  fireEvent.pointerMove(window, { clientX: 300, buttons: 1, pointerId: 3 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("190px");

  fireEvent.pointerDown(handle, { clientX: 100, button: 0, buttons: 1, pointerId: 4 });
  fireEvent.pointerMove(window, { clientX: 130, buttons: 1, pointerId: 4 });
  expect(screen.getByTestId("column-resize-guide")).toBeTruthy();
  fireEvent.blur(window);
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  await waitFor(() => expect(writes).toHaveLength(2));
  fireEvent.pointerMove(window, { clientX: 320, buttons: 1, pointerId: 4 });
  expect(writes).toHaveLength(2);
});

it("opens the core filter editor with the property-menu field selected", async () => {
  const user = userEvent.setup();
  const { writes } = setup(undefined, false, undefined, table => { table.fields[0].operators = ["contains"]; });
  const header = await screen.findByRole("columnheader", { name: /^Name/ });
  await user.click(within(header).getByRole("button", { name: new RegExp(wt("FieldSettings")) }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Filter") }));
  expect((await screen.findByRole("button", { name: wt("Field") })).textContent).toBe("Name");
  expect(writes).toHaveLength(0);
});

it.each(["click", "right-click", "Shift+F10"])("opens the same view settings from the active tab with %s", async entry => {
  const user = userEvent.setup();
  setup();
  const tab = await screen.findByRole("tab", { name: "Orders" });
  if (entry === "click") await user.click(tab);
  else if (entry === "right-click") fireEvent.contextMenu(tab);
  else { tab.focus(); await user.keyboard("{Shift>}{F10}{/Shift}"); }
  const menu = within(await screen.findByRole("menu"));
  expect(menu.getByText(wt("ViewSettings"))).toBeTruthy();
  expect(menu.getByText(wt("SwitchViewType"))).toBeTruthy();
  await user.click(menu.getByRole("menuitem", { name: wt("RenameView") }));
  expect((screen.getByRole("tab", { name: wt("RenameView") }) as HTMLInputElement).value).toBe("Orders");
});

it("removes a visible list operand without losing the surviving ID of a hidden filter property", async () => {
  const user = userEvent.setup();
  const { writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_enterprise" } }], false, undefined, table => {
    withOptions(table);
    table.fields[1].operators = ["in"];
    table.defaultView.view.hidden = ["status"];
    table.defaultView.view.filter = { op: "in", field: "status", values: ["opt_pilot", "opt_enterprise"] };
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  expect(screen.queryByRole("columnheader", { name: /Status/ })).toBeNull();
  await user.click(screen.getByRole("button", { name: /^Status:.*Pilot, Enterprise$/ }));
  const editor = within(screen.getByRole("dialog"));
  const choices = within(editor.getByRole("listbox", { name: "Status" }));
  await user.click(within(choices.getByRole("option", { name: "Pilot", selected: true })).getByRole("button"));
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toEqual({ requestID: expect.any(String), ifViewETag: "dv1", filter: { op: "in", field: "status", values: ["opt_enterprise"] } });
  expect(choices.getByRole("option", { name: "Enterprise", selected: true })).toBeTruthy();
  expect(choices.getByRole("option", { name: "Pilot", selected: false })).toBeTruthy();
});

it.each(["peek", "full page"])("makes stored relation and Page link targets independently openable in the %s", async entry => {
  const user = userEvent.setup();
  setup(
    [{ rowID: "r1", etag: "e1", values: { name: "Plan", assignee: "row_otherxyz", brief: handbook.id } }],
    false, undefined, withKinds, false, entry === "full page" ? "r1" : undefined, undefined,
    { rows: { row_otherxyz: { tableID: "people", title: "Ada" } }, files: { [handbook.id]: { path: handbook.path, kind: "document" } } },
  );
  if (entry === "peek") {
    await user.click(await screen.findByText("Plan"));
    await user.keyboard(" ");
  }
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  expect((await peek.findByRole("link", { name: "Ada" })).getAttribute("href")).toBe("/workspace?nodeID=people&row=row_otherxyz");
  expect(peek.getByRole("link", { name: "Design handbook" }).getAttribute("href")).toBe(`/workspace?nodeID=${handbook.id}`);
  expect(peek.getByRole("button", { name: `${wt("Edit")} Assignee` })).toBeTruthy();
});

it("preserves the order and duplicate relation occurrences when removing one chip by position", async () => {
  const user = userEvent.setup();
  const original = ["row_firstabc", "row_lin", "row_firstabc", "row_otherxyz"];
  const { rows, writes } = setup(
    [{ rowID: "r1", etag: "e1", values: { name: "Plan", assignee: original } }],
    false, undefined, table => {
      withKinds(table);
      table.fields.find(field => field.id === "assignee")!.config.multiple = true;
    }, false, undefined, undefined,
    { rows: Object.fromEntries(people.map(row => [row.rowID, { tableID: "people", title: row.values.name }])) },
  );
  await user.click(await screen.findByText("Plan"));
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const edit = await peek.findByRole("button", { name: `${wt("Edit")} Assignee` });
  expect(peek.getAllByRole("link", { name: "Ada" })).toHaveLength(3);
  await user.click(edit);
  const picker = within(await screen.findByRole("dialog", { name: "Assignee" }));
  const occurrences = picker.getAllByRole("button", { name: `${wt("Remove")} Ada` });
  expect(occurrences).toHaveLength(3);
  await user.click(occurrences[0]);
  await user.tab();
  if (!writes.length) fireEvent.keyDown(picker.getByRole("combobox"), { key: "Tab" });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toEqual([{ row: "r1", expect: { assignee: original }, set: { assignee: ["row_lin", "row_firstabc", "row_otherxyz"] } }]);
  expect(rows[0].values.assignee).toEqual(["row_lin", "row_firstabc", "row_otherxyz"]);
});

it("shows multiline text literally, auto-saves dirty Escape in peek, and commits on Enter", async () => {
  const user = userEvent.setup();
  const original = "# Notes\r\n- one\r\n- two";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: original } }]);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const reader = await peek.findByRole("button", { name: /# Notes/ });
  expect(reader.textContent).toBe(original);
  expect(reader.querySelector("h1, ul")).toBeNull();
  await user.click(reader);
  const editor = peek.getByRole("textbox", { name: "Name" });
  expect(editor).toHaveProperty("value", "# Notes\n- one\n- two");
  await user.keyboard("{Escape}");
  expect(writes).toEqual([]);
  expect(rows[0].values.name).toBe(original);
  await user.click(await peek.findByRole("button", { name: /# Notes/ }));
  await user.keyboard("{Shift>}{Enter}{/Shift}- three");
  expect(writes).toEqual([]);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toEqual([{ row: "r1", expect: { name: original }, set: { name: `${original}\n- three` } }]);
  expect((await peek.findByRole("button", { name: /three/ })).textContent).toBe(`${original}\n- three`);
  await user.click(await peek.findByRole("button", { name: /three/ }));
  await user.keyboard("{Shift>}{Enter}{/Shift}- four{Enter}");
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1].updates).toEqual([{ row: "r1", expect: { name: `${original}\n- three` }, set: { name: `${original}\n- three\n- four` } }]);
  expect((await peek.findByRole("button", { name: /four/ })).textContent).toBe(`${original}\n- three\n- four`);
});

it.each(["peek", "full page"])("shows the editor's name and time in the %s even without audit columns", async entry => {
  const user = userEvent.setup();
  const meta = { createdAt: "2026-11-01T00:00:00Z", createdBy: "key_creator", updatedAt: "2026-11-02T00:00:00Z", updatedBy: "key_writer" };
  setup([{ rowID: "r1", etag: "e1", values: { name: "Plan" }, meta }], false, undefined, undefined, false, entry === "full page" ? "r1" : undefined, undefined, { principals: { key_writer: { name: "Ada" } } });
  if (entry === "peek") {
    await user.click(await screen.findByText("Plan"));
    await user.keyboard(" ");
  }
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const attribution = await peek.findByText(/Edited by Ada/);
  expect(attribution.querySelector("time")?.getAttribute("datetime")).toBe(meta.updatedAt);
  expect(attribution.querySelector("time")?.getAttribute("title")).toBe(meta.updatedAt);
  expect(peek.queryByText(meta.createdBy)).toBeNull();
  expect(peek.queryByText(meta.updatedBy)).toBeNull();
  expect(mockGet()).not.toHaveBeenCalledWith("/api/v1/apikeys/{apiKeyID}", expect.anything());
});

it("shows aria-sort on sorted column headers but does not offer F2 header rename", async () => {
  const { writes } = setup(undefined, false, undefined, table => { table.defaultView.view.sort = [{ field: "amount", desc: true }]; });
  const header = await screen.findByRole("columnheader", { name: /Amount/ });
  expect(header.getAttribute("aria-sort")).toBe("descending");
  expect(header.getAttribute("aria-description")).toBe(`${wt("SortPriority")} 1`);
  expect(screen.getByRole("columnheader", { name: /Name/ }).getAttribute("aria-sort")).toBeNull();
  fireEvent.keyDown(within(header).getByRole("button"), { key: "F2" });
  expect(within(header).queryByRole("textbox")).toBeNull();
  expect(writes).toEqual([]);
});

it("fits a column to its widest loaded cell on double-click", async () => {
  const { writes } = setup();
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ measureText: (value: string) => ({ width: value.length * 10.03 }) } as CanvasRenderingContext2D);
  const grid = await screen.findByRole("grid");
  const handle = within(grid.querySelector<HTMLElement>('th[data-field="name"]')!).getByRole("separator", { name: wt("ResizeColumn") });
  fireEvent.doubleClick(handle);
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].widths).toEqual({ name: 89 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("89px");
});

it("reorders columns without moving rows", async () => {
  const { table, rows, writes } = setup();
  const grid = await screen.findByRole("grid");
  const drag = within(grid).getByRole("button", { name: `Score · ${wt("FieldSettings")}` });
  const target = grid.querySelector<HTMLElement>('th[data-field="amount"]')!;
  fireEvent.dragStart(drag, { dataTransfer: { setData: vi.fn(), effectAllowed: "" } });
  fireEvent.dragOver(target, { clientX: 0 });
  fireEvent.drop(target);
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].fieldOrder).toEqual(["name", "score", "amount"]);
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3"]);
  expect(table.defaultView.view.fieldOrder).toEqual(["name", "score", "amount"]);
});

it("pastes a 3 by 3 TSV through one cell-write receipt", async () => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Before 1", amount: 1, score: 0.01 } },
    { rowID: "r2", etag: "e2", values: { name: "Before 2", amount: 2, score: 0.02 } },
    { rowID: "r3", etag: "e3", values: { name: "Before 3", amount: 3, score: 0.03 } },
  ]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "Dune\t15\t0.5\nArrakis\t20\t0.2\nSpice\t30\t0.1" } });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toHaveLength(3);
  expect(writes[0].updates?.reduce((sum, update) => sum + Object.keys(update.set ?? {}).length, 0)).toBe(9);
  expect(requestKeys).toHaveLength(1);
  expect(rows.map(row => row.values.name)).toEqual(["Dune", "Arrakis", "Spice"]);
  expect(rows.map(row => row.values.amount)).toEqual([15, 20, 30]);
});

it("refuses paste past the last loaded row without updating the prefix or appending", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const last = within(await screen.findByRole("gridcell", { name: "Name · r3" }));
  await user.click(await last.findByText("Later"));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "Overwrite\nAppend" } });
  expect(writes).toEqual([]);
  expect(mockPost().mock.calls.filter(([path]) => path.endsWith("/rows"))).toEqual([]);
  expect(rows.map(row => row.values.name)).toEqual(["Dune", "", "Later"]);
  expect((await screen.findByRole("alert")).textContent).toContain(wt("PasteRowsExisting"));
});

it("asks before creating unknown options and pasting them", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Dune", status: "opt_pilot" } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "New status" } });
  const dialog = await screen.findByRole("dialog", { name: wt("NewOptions") });
  expect(within(dialog).getByText("Status · New status")).toBeTruthy();
  expect(writes).toHaveLength(0);
  await user.click(within(dialog).getByRole("button", { name: wt("CreatePaste") }));
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].createOptions).toBe(true);
  expect(rows[0].values.status).toBe("opt_new_status");
});

it("rejects an invalid pasted number before sending any write", async () => {
  chooseLocale("zh-Hans");
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const original = structuredClone(rows);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "Changed\tnot-a-number" } });
  expect((await screen.findByRole("alert")).textContent).toMatch(/行 1 · Amount/);
  expect(writes).toHaveLength(0);
  expect(rows).toEqual(original);
});

it("fills a selected title range down with one write", async () => {
  const user = userEvent.setup();
  const initial = [
    { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Arrakis", amount: 3, score: 0.25 } },
    { rowID: "r3", etag: "e3", values: { name: "Spice", amount: 1, score: 0.1 } },
    { rowID: "r4", etag: "e4", values: { name: "Guild", amount: 2, score: 0.2 } },
  ];
  const { rows, writes, requestKeys } = setup(initial);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{ArrowDown}{/Shift}");
  await user.keyboard("{Control>}d{/Control}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(requestKeys).toHaveLength(1);
  expect(rows.map(row => row.values.name)).toEqual(["Dune", "Dune", "Dune", "Dune"]);
  expect(writes[0].updates).toHaveLength(3);
});

it.each(["paste", "fill"])("names the unresolved cell that blocks a range %s without writing or moving the selection", async action => {
  const user = userEvent.setup();
  const { rows, writes, failNext } = setup();
  const original = structuredClone(rows);
  const blocked = await screen.findByRole("gridcell", { name: "Name · r3" });
  failNext(new TypeError("network down"));
  await user.click(blocked);
  await user.keyboard("{Enter}!{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(writes).toHaveLength(1);

  const start = screen.getByRole("gridcell", { name: "Name · r1" });
  await user.click(start);
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{/Shift}");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  if (action === "paste") {
    fireEvent.paste(proxy, { clipboardData: { getData: () => "Replacement" } });
  } else {
    await user.keyboard("{Control>}d{/Control}");
  }

  expect((await screen.findByRole("alert")).textContent).toBe("Row 3 · Name: Nothing was written. Resolve the pending edit and try again.");
  expect(writes).toHaveLength(1);
  expect(rows).toEqual(original);
  expect(blocked.textContent).toContain("Later!");
  expect(blocked.getAttribute("title")).toBe(wt("WriteFailed"));
  expect(blocked.getAttribute("aria-selected")).toBe("true");
  expect(start.getAttribute("aria-description")).toBe(wt("RangeSelected"));
  expect(document.activeElement).toBe(proxy);
});

it.each(["paste", "fill"])("blocks a range %s when its unchanged destination has an unresolved draft", async action => {
  const user = userEvent.setup();
  const { table, rows, writes, failNext } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Dune", industry: "Shared", amount: 15, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Arrakis", industry: "Different", amount: 3, score: 0.25 } },
    { rowID: "r3", etag: "e3", values: { name: "Spice", industry: "Shared", amount: 1, score: 0.1 } },
  ], false, undefined, current => {
    current.fields[1] = { ...current.fields[1], id: "industry", name: "Industry", kind: "text" };
    current.defaultView.view.fieldOrder[1] = "industry";
  });
  const blocked = await screen.findByRole("gridcell", { name: "Industry · r3" });
  failNext(new TypeError("network down"));
  await user.click(blocked);
  await user.keyboard("{Enter}!{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  const priorWrites = writes.length;

  const start = screen.getByRole("gridcell", { name: "Industry · r1" });
  await user.click(start);
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{/Shift}");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  if (action === "paste") {
    fireEvent.paste(proxy, { clipboardData: { getData: () => "Shared" } });
  } else {
    await user.keyboard("{Control>}d{/Control}");
  }

  expect((await screen.findByRole("alert")).textContent).toBe("Row 3 · Industry: Nothing was written. Resolve the pending edit and try again.");
  expect(writes).toHaveLength(priorWrites);
  expect(rows[1].values.industry).toBe("Different");
  expect(rows[2].values.industry).toBe("Shared");
  expect(blocked.textContent).toContain("Shared!");
  expect(blocked.getAttribute("aria-selected")).toBe("true");
  expect(start.getAttribute("aria-description")).toBe(wt("RangeSelected"));
  expect(document.activeElement).toBe(proxy);
  expect(table.fields[1].name).toBe("Industry");
});

it.each(["return", "tab", "click-away"] as const)("keeps a failed cell write reachable by mark, click, and keyboard after %s commit", async commitPath => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys, failNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const other = screen.getByRole("gridcell", { name: "Amount · r2" });
  failNext(new TypeError("service stopped"));
  await user.dblClick(title);
  const editor = screen.getByRole("textbox", { name: "Name" });
  await user.clear(editor);
  await user.type(editor, `Draft ${commitPath}`);
  if (commitPath === "return") await user.keyboard("{Enter}");
  else if (commitPath === "tab") await user.keyboard("{Tab}");
  else await user.click(other);

  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(title.textContent).toContain(`Draft ${commitPath}`);
  const mark = within(title).getByRole("button", { name: wt("NotSaved") });
  expect(mark).toBeTruthy();

  await user.click(other);
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  await user.click(mark);
  const viaMark = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(viaMark).getByRole("button", { name: wt("Retry") })).toBeTruthy();
  expect(within(viaMark).getByRole("button", { name: wt("DiscardShort") })).toBeTruthy();

  await user.click(other);
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  await user.click(title);
  const viaCell = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(viaCell).getByRole("button", { name: wt("Retry") })).toBeTruthy();

  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("{ArrowUp}");
  const viaKeyboard = await screen.findByRole("dialog", { name: wt("WriteStatus") });

  await user.click(within(viaKeyboard).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe(`Draft ${commitPath}`));
  await waitFor(() => expect(within(title).queryByRole("button", { name: wt("NotSaved") })).toBeNull());
  expect(writes).toHaveLength(2);
  expect(requestKeys[0]).toBe(requestKeys[1]);

  failNext(new TypeError("service stopped"));
  await user.dblClick(title);
  const second = screen.getByRole("textbox", { name: "Name" });
  await user.clear(second);
  await user.type(second, "Will discard");
  await user.click(other);
  const discardDialog = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(discardDialog).getByRole("button", { name: wt("DiscardShort") }));
  await waitFor(() => expect(title.textContent).toContain(`Draft ${commitPath}`));
  expect(title.textContent).not.toContain("Will discard");
  expect(rows[0].values.name).toBe(`Draft ${commitPath}`);
  expect(writes).toHaveLength(3);
});

it("keeps a failed cell draft and Retry reachable across a failed focus refresh", async () => {
  const user = userEvent.setup();
  const { rows, requestKeys, failNext, cache } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const other = screen.getByRole("gridcell", { name: "Amount · r2" });
  failNext(new TypeError("service stopped"));
  await user.dblClick(title);
  const editor = screen.getByRole("textbox", { name: "Name" });
  await user.clear(editor);
  await user.type(editor, "Survives outage refresh");
  await user.click(other);
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(other);

  const post = mockPost().getMockImplementation()!;
  let outage = true;
  mockPost().mockImplementation(async (path, options) => {
    if (outage) throw new TypeError("service stopped");
    return post(path, options);
  });
  await refreshRows(cache);
  await screen.findByRole("alert");
  expect(screen.getByRole("grid")).toBeTruthy();
  expect(title.textContent).toContain("Survives outage refresh");

  outage = false;
  await user.click(within(title).getByRole("button", { name: wt("NotSaved") }));
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(popover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Survives outage refresh"));
  expect(requestKeys[0]).toBe(requestKeys[1]);
});

it("pastes a 3 by 2 CJK and English TSV into A9:B11 of a 12-row table without touching other cells", async () => {
  const user = userEvent.setup();
  const initial = Array.from({ length: 12 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { name: `A${index + 1}`, colB: `B${index + 1}`, colC: `C${index + 1}` },
  }));
  const { rows, writes } = setup(initial, false, undefined, current => {
    current.fields = [
      { ...current.fields[0], id: "name", name: "A", kind: "text" },
      { ...current.fields[0], id: "colB", name: "B", kind: "text", primary: false },
      { ...current.fields[0], id: "colC", name: "C", kind: "text", primary: false },
    ];
    current.defaultView.view.fieldOrder = ["name", "colB", "colC"];
  });
  await user.click(await screen.findByRole("gridcell", { name: "A · r9" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => "b2中文\tEnglish-α\n第二行\tvalue-2\nlast中文\tEN-3" },
  });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(rows[8].values).toEqual({ name: "b2中文", colB: "English-α", colC: "C9" });
  expect(rows[9].values).toEqual({ name: "第二行", colB: "value-2", colC: "C10" });
  expect(rows[10].values).toEqual({ name: "last中文", colB: "EN-3", colC: "C11" });
  expect(rows[7].values).toEqual({ name: "A8", colB: "B8", colC: "C8" });
  expect(rows[11].values).toEqual({ name: "A12", colB: "B12", colC: "C12" });
});

it("shows a localized message without raw codes for an oversize paste and updates live on language change", async () => {
  const user = userEvent.setup();
  const { writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  const huge = Array.from({ length: 114 }, (_, index) => `row-${index + 1}`).join("\n");
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => huge },
  });
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain("100");
  expect(alert.textContent).toContain("114");
  expect(alert.textContent).not.toMatch(/limit_exceeded/i);
  expect(writes).toHaveLength(0);
  act(() => { chooseLocale("zh-Hans"); });
  await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("一次最多粘贴 100 行"));
  expect(screen.getByRole("alert").textContent).not.toMatch(/limit_exceeded/i);
});

it("reformats currency and date cells live when switching interface language without reloading", async () => {
  const initial: Row[] = [{
    rowID: "r1",
    etag: "e1",
    values: { name: "Acme", revenue: 10931.25, signed: "2026-03-15", scheduled: "2026-01-01T00:15:00Z" },
  }];
  setup(initial, false, undefined, current => {
    current.fields = [
      { ...current.fields[0], id: "name", name: "Name", kind: "text" },
      { ...current.fields[1], id: "revenue", name: "Revenue", kind: "number", config: { format: "currency", currency: "CNY", decimals: 2 } },
      { ...current.fields[1], id: "signed", name: "Signed", kind: "date", config: {} },
      { ...current.fields[1], id: "scheduled", name: "Scheduled", kind: "date", config: { withTime: true } },
    ];
    current.defaultView.view.fieldOrder = ["name", "revenue", "signed", "scheduled"];
  });
  const revenueCell = await screen.findByRole("gridcell", { name: "Revenue · r1" });
  const signedCell = screen.getByRole("gridcell", { name: "Signed · r1" });
  const scheduledCell = screen.getByRole("gridcell", { name: "Scheduled · r1" });
  const expectedEnMoney = new Intl.NumberFormat("en-US", { style: "currency", currency: "CNY", minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(10931.25);
  const expectedZhMoney = new Intl.NumberFormat("zh-CN", { style: "currency", currency: "CNY", minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(10931.25);
  expect(revenueCell.textContent).toContain(expectedEnMoney);
  expect(signedCell.textContent).toContain("15 Mar 2026");
  expect(scheduledCell.textContent).toContain("1 Jan 2026 00:15");
  act(() => { chooseLocale("zh-Hans"); });
  await waitFor(() => expect(revenueCell.textContent).toContain(expectedZhMoney));
  expect(signedCell.textContent).toContain("2026年3月15日");
  expect(scheduledCell.textContent).toContain("2026年1月1日 00:15");
  act(() => { chooseLocale("en"); });
  await waitFor(() => expect(revenueCell.textContent).toContain(expectedEnMoney));
  expect(signedCell.textContent).toContain("15 Mar 2026");
  expect(scheduledCell.textContent).toContain("1 Jan 2026 00:15");
});

it("suppresses the properties-changed banner for own edits and clears it after Refresh", async () => {
  const user = userEvent.setup();
  const { table, cache } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task" } }], false, undefined, current => {
    current.fields = [
      current.fields[0],
      { ...current.fields[1], id: "status", name: "Status", kind: "select", config: { options: [{ id: "opt_a", name: "Alpha", color: "blue" }] }, optionsPage: { offset: 0, total: 1, complete: true } },
    ];
    current.defaultView.view.fieldOrder = ["name", "status"];
  });
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  vi.spyOn(client, "PATCH").mockImplementation(async (path: string, options: unknown) => {
    const body = (options as { body?: { createOptions?: boolean; name?: string } }).body;
    if (path.includes("/fields/") && body?.name) {
      const field = table.fields.find(item => item.id === "status")!;
      field.name = body.name;
    }
    const response = await patch(path, options);
    if (body?.createOptions) table.definitionETag = "d2";
    return response;
  });

  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("AuditCustom{Enter}");
  await waitFor(() => expect(table.definitionETag).toBe("d2"));
  expect(screen.queryByText(wt("PropertiesChangedElsewhere"))).toBeNull();

  await user.click(screen.getByRole("button", { name: /^Status/ }));
  const renameInput = await screen.findByRole("textbox", { name: wt("PropertyName") });
  await user.clear(renameInput);
  await user.type(renameInput, "Stage{Enter}");
  await screen.findByRole("button", { name: /^Stage/ });
  expect(screen.queryByText(wt("PropertiesChangedElsewhere"))).toBeNull();

  table.definitionETag = "d99";
  cache.setQueryData(["table-core", table.id, "table"], structuredClone(table));
  const banner = await screen.findByText(wt("PropertiesChangedElsewhere"));
  expect(banner).toBeTruthy();
  await user.click(within(banner.closest('[role="status"]')!).getByRole("button", { name: wt("Refresh") }));
  await waitFor(() => expect(screen.queryByText(wt("PropertiesChangedElsewhere"))).toBeNull());
});

it("keeps cell values visible while date, relation, file and audit floating editors are open", async () => {
  const user = userEvent.setup();
  const initial: Row[] = [{
    rowID: "r1",
    etag: "e1",
    values: { name: "Task", due: "2026-03-15", owner: "row_lin", doc: handbook.id, created: "2026-01-02T03:04:00Z" },
  }];
  setup(initial, false, undefined, current => {
    current.fields = [
      current.fields[0],
      { ...current.fields[1], id: "due", name: "Due", kind: "date", config: {} },
      { ...current.fields[1], id: "owner", name: "Owner", kind: "relation", config: { table: "people" } },
      { ...current.fields[1], id: "doc", name: "Doc", kind: "file", config: {} },
      { ...current.fields[1], id: "created", name: "Created", kind: "createdAt", writable: false, config: {} },
    ];
    current.defaultView.view.fieldOrder = ["name", "due", "owner", "doc", "created"];
  }, false, undefined, undefined, {
    rows: { row_lin: { tableID: "people", title: "林晓" } },
    files: { [handbook.id]: { path: handbook.path, kind: "document" } },
  });

  const dueCell = await screen.findByRole("gridcell", { name: "Due · r1" });
  expect(dueCell.textContent).toContain("15 Mar 2026");
  await user.click(dueCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: "Due" });
  expect(dueCell.textContent).toContain("15 Mar 2026");
  await user.keyboard("{Escape}");

  const ownerCell = screen.getByRole("gridcell", { name: "Owner · r1" });
  expect(ownerCell.textContent).toContain("林晓");
  await user.click(ownerCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: "Owner" });
  expect(ownerCell.textContent).toContain("林晓");
  await user.keyboard("{Escape}");

  const docCell = screen.getByRole("gridcell", { name: "Doc · r1" });
  expect(docCell.textContent).toContain("Design handbook");
  await user.click(docCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: wt("PageLinkProperty") });
  expect(docCell.textContent).toContain("Design handbook");
  await user.keyboard("{Escape}");

  const createdCell = screen.getByRole("gridcell", { name: "Created · r1" });
  expect(createdCell.textContent).toContain("2 Jan 2026 03:04");
  await user.click(createdCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: "Created" });
  expect(createdCell.textContent).toContain("2 Jan 2026 03:04");
});

it("anchors inline number validation beside the cell with destructive ring without duplicating it in the footer", async () => {
  const user = userEvent.setup();
  setup();
  const amountCell = await screen.findByRole("gridcell", { name: "Amount · r1" });
  await user.click(amountCell);
  await user.keyboard("12x{Enter}");
  const alerts = await screen.findAllByRole("alert");
  expect(alerts).toHaveLength(1);
  expect(alerts[0].textContent).toBe(wt("InvalidNumber"));
  const input = screen.getByRole("textbox", { name: "Amount" });
  expect(input.getAttribute("aria-describedby")).toBe(alerts[0].id);
  expect(amountCell.className).toContain("var(--destructive)");
  expect(amountCell.closest("tr")?.getAttribute("style")).toContain("height: 34px");
});

it("scopes multi-row cell_conflict to the reported row and preserves sibling drafts on Use current and Discard", async () => {
  const user = userEvent.setup();
  const initial: Row[] = [
    { rowID: "r1", etag: "e1", values: { name: "A1", amount: 1 } },
    { rowID: "r2", etag: "e2", values: { name: "A2", amount: 2 } },
    { rowID: "r3", etag: "e3", values: { name: "A3", amount: 3 } },
  ];
  const { writes, returnNext } = setup(initial);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  returnNext({
    status: "failed",
    items: [],
    error: { code: "cell_conflict", message: "Observed cells differ", rowID: "r1", current: { name: "Remote R1" } },
  });
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => "New1\t10\nNew2\t20\nNew3\t30" },
  });
  const conflictPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(conflictPopover).getByText("Remote R1")).toBeTruthy();

  const r1Name = screen.getByRole("gridcell", { name: "Name · r1" });
  const r1Amount = screen.getByRole("gridcell", { name: "Amount · r1" });
  const r2Name = screen.getByRole("gridcell", { name: "Name · r2" });
  const r2Amount = screen.getByRole("gridcell", { name: "Amount · r2" });
  const r3Name = screen.getByRole("gridcell", { name: "Name · r3" });
  const r3Amount = screen.getByRole("gridcell", { name: "Amount · r3" });
  expect(r1Name.className).toContain("after:bg-warning");
  expect(r1Amount.className).toContain("ring-destructive");
  expect(r2Name.className).toContain("ring-destructive");
  expect(r2Name.className).not.toContain("after:bg-warning");
  expect(r3Name.className).not.toContain("after:bg-warning");

  await user.click(within(conflictPopover).getByRole("button", { name: wt("UseCurrent") }));
  await waitFor(() => expect(r1Name.textContent).toContain("Remote R1"));
  expect(r1Amount.textContent).toContain("10");
  expect(r2Name.textContent).toContain("New2");
  expect(r2Amount.textContent).toContain("20");
  expect(r3Name.textContent).toContain("New3");
  expect(r3Amount.textContent).toContain("30");

  await user.click(r2Name);
  const rejectedPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(rejectedPopover).queryByText("Remote R1")).toBeNull();
  await user.click(within(rejectedPopover).getByRole("button", { name: wt("Discard") }));
  await waitFor(() => expect(r2Name.textContent).toContain("A2"));
  expect(r2Amount.textContent).toContain("20");
  expect(r3Name.textContent).toContain("New3");
  expect(r3Amount.textContent).toContain("30");
  expect(writes).toHaveLength(1);
});

it("hydrates unhydrated cross-chunk rows before fillDown and sends complete atomic updates", async () => {
  const user = userEvent.setup();
  const initial: Row[] = Array.from({ length: 110 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { name: `Row ${index + 1}`, amount: index + 1 },
  }));
  const exactCalls: string[][] = [];
  const { writes } = setup(initial);
  const post = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = (options as { body?: { rows?: string[] } }).body;
    if (Array.isArray(body?.rows) && typeof body.rows[0] === "string") exactCalls.push(body.rows);
    return post(path, options);
  });

  await screen.findByText("Row 1");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Control>}a{/Control}");
  await user.keyboard("{Control>}d{/Control}");
  expect((await screen.findByRole("alert")).textContent).toContain("100");
  expect(writes).toHaveLength(0);

  const narrowInitial: Row[] = Array.from({ length: 105 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { name: `Row ${index + 1}`, amount: index + 1 },
  }));
  cleanup();
  exactCalls.length = 0;
  const second = setup(narrowInitial);
  const post2 = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = (options as { body?: { rows?: string[] } }).body;
    if (Array.isArray(body?.rows) && typeof body.rows[0] === "string") exactCalls.push(body.rows);
    return post2(path, options);
  });
  await screen.findByText("Row 1");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{/Shift}");
  await user.keyboard("{Meta>}{End}{/Meta}");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  for (let step = 0; step < 100; step++) {
    await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  }
  await user.keyboard("{Control>}d{/Control}");
  await waitFor(() => expect(second.writes).toHaveLength(1));
  expect(exactCalls.some(ids => ids.includes("r101"))).toBe(true);
  expect(second.writes[0].updates).toHaveLength(100);
  expect(second.writes[0].updates?.find(update => update.row === "r101")).toMatchObject({
    row: "r101",
    set: { name: "Row 1" },
    expect: { name: "Row 101" },
  });
});

it("keeps New and New row enabled while later skeleton pages load and omits position on end insert", async () => {
  const user = userEvent.setup();
  const { table } = setup([], false);
  let releasePage2!: () => void;
  const page2 = new Promise<void>(resolve => { releasePage2 = resolve; });
  const rows = numberedRows(500);
  const insertBodies: Record<string, unknown>[] = [];
  vi.mocked(client.POST).mockImplementation(async (_path: string, options: { body: { fields?: string[]; rows?: (string | Record<string, unknown>)[]; after?: string; position?: unknown } }) => {
    const body = options.body;
    if (Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertBodies.push(body);
      return ok({ status: "committed", items: [{ action: "insert", rowID: "r-appended", etag: "e-new" }] });
    }
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []) };
    if (Array.isArray(body.rows)) return ok({ ...base, kind: "exact", items: rows.filter(row => body.rows!.includes(row.rowID)).map(row => ({ row })) });
    if (body.after) await page2;
    return ok({ ...base, kind: "rows", viewID: "default", viewETag: "dv1", queryRev: "dq1", total: 600, items: body.after ? [] : rows.map(row => ({ ...row, values: {} })), pagination: { has_more_before: false, has_more_after: !body.after, after_cursor: body.after ? undefined : "next" } });
  });
  await screen.findByText("Order 1");
  const newButton = screen.getByRole<HTMLButtonElement>("button", { name: wt("AddRecord") });
  const newRowButton = screen.getByRole<HTMLButtonElement>("button", { name: wt("NewRow") });
  expect(newButton.disabled).toBe(false);
  expect(newRowButton.disabled).toBe(false);
  await user.click(newRowButton);
  await waitFor(() => expect(insertBodies).toHaveLength(1));
  expect(insertBodies[0]).not.toHaveProperty("position");
  await act(async () => { releasePage2(); });
});

it("renders singular 1 row count, preserves duplicate relation chip name width, unifies peek icons and full multiSelect chips, and hides raw field IDs", async () => {
  const user = userEvent.setup();
  const duplicateRows: Row[] = [{
    rowID: "r1",
    etag: "e1",
    values: {
      name: "Deal",
      due: "2026-03-15",
      contacts: ["row_lin001", "row_lin002"],
      tags: ["opt_a", "opt_b", "opt_c"],
    },
  }];
  setup(duplicateRows, false, undefined, current => {
    current.fields = [
      current.fields[0],
      { ...current.fields[1], id: "due", name: "Due", kind: "date", config: {} },
      { ...current.fields[1], id: "contacts", name: "Contacts", kind: "relation", config: { table: "people", multiple: true } },
      { ...current.fields[1], id: "tags", name: "Tags", kind: "multiSelect", config: { options: [
        { id: "opt_a", name: "Alpha", color: "blue" },
        { id: "opt_b", name: "Beta", color: "green" },
        { id: "opt_c", name: "Gamma", color: "red" },
      ] }, optionsPage: { offset: 0, total: 3, complete: true } },
    ];
    current.defaultView.view.fieldOrder = ["name", "due", "contacts", "tags"];
  }, false, undefined, undefined, {
    rows: {
      row_lin001: { tableID: "people", title: "林晓" },
      row_lin002: { tableID: "people", title: "林晓" },
    },
  });

  await screen.findByText("Deal");
  expect(screen.getByText(wt("RecordCountOne"))).toBeTruthy();

  const contactsCell = screen.getByRole("gridcell", { name: "Contacts · r1" });
  const nameSpans = within(contactsCell).getAllByText("林晓");
  expect(nameSpans).toHaveLength(2);
  expect(nameSpans[0].className).toContain("min-w-");
  const detailSpan = within(contactsCell).getByText("lin001");
  expect(detailSpan.className).not.toContain("shrink-0");

  const tagsCell = screen.getByRole("gridcell", { name: "Tags · r1" });
  expect(within(tagsCell).getByText("+1")).toBeTruthy();

  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = await screen.findByRole("region", { name: wt("Details") });
  expect(peek.className).toContain("sm:absolute");
  expect(peek.className).toContain("w-[min(var(--peek-width),100%)]");
  expect(peek.className).toContain("@max-[1000px]/row-peek:shadow-peek");
  expect(within(peek).getByText("Alpha")).toBeTruthy();
  expect(within(peek).getByText("Beta")).toBeTruthy();
  expect(within(peek).getByText("Gamma")).toBeTruthy();
  expect(within(peek).queryByText("+1")).toBeNull();
  const dueHeaderIcon = screen.getByRole("columnheader", { name: /^Due/ }).querySelector("svg")?.getAttribute("class");
  const duePeekIcon = within(peek).getByTitle("Due").querySelector("svg")?.getAttribute("class");
  expect(duePeekIcon?.includes("lucide-calendar") && !duePeekIcon?.includes("lucide-calendar-days")).toBe(true);
  expect(dueHeaderIcon?.includes("lucide-calendar")).toBe(true);
});

it("resends only remaining non-discarded cells with updated expect on Keep mine after partial discard", async () => {
  const user = userEvent.setup();
  const initial: Row[] = [
    { rowID: "r1", etag: "e1", values: { name: "A1", amount: 1 } },
    { rowID: "r2", etag: "e2", values: { name: "A2", amount: 2 } },
  ];
  const { rows, writes, returnNext } = setup(initial);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  returnNext({
    status: "failed",
    items: [],
    error: { code: "cell_conflict", message: "Observed cells differ", rowID: "r1", current: { name: "Remote R1" } },
  });
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => "Mine1\t10\nMine2\t20" },
  });
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.keyboard("{Escape}");

  await user.click(screen.getByRole("gridcell", { name: "Amount · r2" }));
  const rejected = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(rejected).getByRole("button", { name: wt("Discard") }));

  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  const conflict = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(conflict).getByRole("button", { name: wt("KeepMine") }));
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1].updates).toEqual([
    { row: "r1", set: { name: "Mine1", amount: 10 }, expect: { name: "Remote R1", amount: 1 } },
    { row: "r2", set: { name: "Mine2" }, expect: { name: "A2" } },
  ]);
  expect(rows[0].values).toEqual({ name: "Mine1", amount: 10 });
  expect(rows[1].values).toEqual({ name: "Mine2", amount: 2 });
});

it("omits raw field IDs from the table field-hit location banner", async () => {
  const fieldID = "field_00000000000000000000000009";
  const table = structuredClone(tableFixture);
  table.fields = [table.fields[0], { ...table.fields[1], id: fieldID, name: "Budget", kind: "number", description: "Annual budget" }];
  table.defaultView.view.fieldOrder = ["name", fieldID];
  table.defaultView.view.hidden = [];
  vi.spyOn(client, "GET").mockResolvedValue(ok(table));
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { rows?: string[]; fields: string[] } }).body;
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields) };
    return ok(body.rows
      ? { ...base, kind: "exact", items: [] }
      : { ...base, kind: "rows", viewID: "default", viewETag: "dv1", queryRev: "dq1", items: [], total: 0, pagination: { has_more_before: false, has_more_after: false } });
  });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={cache}><TableCoreGrid node={gridNode} fieldPath={fieldID} /></QueryClientProvider>);
  const banner = await screen.findByText("Budget", { selector: "strong" });
  const location = banner.closest('[aria-current="location"]')!;
  expect(location.textContent).toContain("Budget");
  expect(location.textContent).toContain("Number");
  expect(location.textContent).not.toContain(fieldID);
});

it("does not schedule background skeleton pagination through requestIdleCallback on mount", async () => {
  const originalRequestIdle = window.requestIdleCallback;
  const idleSpy = vi.fn(() => 1);
  window.requestIdleCallback = idleSpy as unknown as typeof window.requestIdleCallback;
  try {
    const initial = numberedRows(502);
    const { tableQueries } = setup(initial);
    await screen.findByText("Order 1");
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
    expect(tableQueries).toHaveLength(1);
    expect(idleSpy).not.toHaveBeenCalled();
  } finally {
    window.requestIdleCallback = originalRequestIdle;
  }
});

it.each([
  { row: "order-500", expectedPages: 2, expectedNext: "order-501" },
  { row: "order-10", expectedPages: 1, expectedNext: "order-11" },
])("pages full-page initialRow $row at boundary without over-fetching", async ({ row, expectedPages, expectedNext }) => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  const initial = numberedRows(1200);
  const { tableQueries } = setup(initial, false, openRow, undefined, false, row);
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const next = peek.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") });
  const prev = peek.getByRole<HTMLButtonElement>("button", { name: wt("PreviousRow") });
  await waitFor(() => expect(next.disabled).toBe(false));
  expect(prev.disabled).toBe(false);
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
  expect(tableQueries).toHaveLength(expectedPages);
  await user.click(next);
  expect(openRow).toHaveBeenCalledWith(expectedNext);
});

it("does not eagerly crawl pages for full-page initialRow beyond page 1 and loads neighbors on demand", async () => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  const initial = numberedRows(1200);
  const { tableQueries } = setup(initial, false, openRow, undefined, false, "order-505");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name: "Order 505" });
  const next = peek.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") });
  const prev = peek.getByRole<HTMLButtonElement>("button", { name: wt("PreviousRow") });
  await waitFor(() => expect(next.disabled).toBe(false));
  expect(prev.disabled).toBe(false);
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
  expect(tableQueries).toHaveLength(1);
  await user.click(next);
  await waitFor(() => expect(openRow).toHaveBeenCalledWith("order-506"));
  expect(tableQueries).toHaveLength(2);
});

it("keeps normal grid mode at page 1 without eager crawl and navigates full-page initialRow across three pages", async () => {
  const user = userEvent.setup();
  const initial = numberedRows(1200);
  const first = setup(initial);
  await screen.findByText("Order 1");
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
  expect(first.tableQueries).toHaveLength(1);
  cleanup();

  const openRow = vi.fn();
  const page3 = setup(initial, false, openRow, undefined, false, "order-1100");
  const peek3 = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek3.findByRole("button", { name: "Order 1100" });
  await waitFor(() => expect(peek3.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") }).disabled).toBe(false));
  expect(page3.tableQueries).toHaveLength(1);
  await user.keyboard("{Meta>}{ArrowDown}{/Meta}");
  await waitFor(() => expect(openRow).toHaveBeenCalledWith("order-1101"));
  expect(page3.tableQueries).toHaveLength(3);
  cleanup();

  const openBoundary = vi.fn();
  const page2End = setup(initial, false, openBoundary, undefined, false, "order-1000");
  const peek2End = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek2End.findByRole("button", { name: "Order 1000" });
  await waitFor(() => expect(peek2End.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") }).disabled).toBe(false));
  await user.click(peek2End.getByRole("button", { name: wt("NextRow") }));
  await waitFor(() => expect(openBoundary).toHaveBeenCalledWith("order-1001"));
  expect(page2End.tableQueries).toHaveLength(3);
  cleanup();

  const openMissing = vi.fn();
  const missingInitial = [...numberedRows(1200), { rowID: "order-hidden", etag: "eh", values: { name: "Hidden row" } }];
  const missing = setup(missingInitial, false, openMissing, table => {
    table.defaultView.view.filter = { field: "name", op: "contains", value: "Order" };
  }, false, "order-hidden");
  const peekMissing = within(await screen.findByRole("region", { name: wt("Details") }));
  await peekMissing.findByRole("button", { name: "Hidden row" });
  const nextMissing = peekMissing.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") });
  await waitFor(() => expect(nextMissing.disabled).toBe(false));
  await user.click(nextMissing);
  await waitFor(() => expect(missing.tableQueries).toHaveLength(3));
  await waitFor(() => expect(nextMissing.disabled).toBe(true));
  expect(openMissing).not.toHaveBeenCalled();
});

it("preserves an unsubmitted open-editor draft on a failed insert across ReadMismatch recovery and toolbar New", async () => {
  const user = userEvent.setup();
  const { rows, cache, table } = setup();
  const post = mockPost().getMockImplementation()!;
  let failInsert = true;
  let mismatchView = false;
  let insertSeq = 0;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; fields?: string[]; position?: { after?: string }; view?: string };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      if (failInsert) throw new TypeError("service unreachable");
      const id = `r-saved-${++insertSeq}`;
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, { rowID: id, etag: `e-${id}`, values: {} });
      return ok({ status: "committed", items: [{ action: "insert", rowID: id, etag: `e-${id}` }] });
    }
    if (mismatchView && (path.endsWith("/rows/query") || path.endsWith("/rows/window")) && !body.rows) {
      return ok({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: "default", viewETag: "other-version", queryRev: "other-query-rev", fields: fieldHeaders(table, body.fields ?? []), items: [], total: 0, pagination: { has_more_before: false, has_more_after: false } });
    }
    return post(path, options);
  });

  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Open draft");
  const failedCellBeforeMismatch = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  await within(failedCellBeforeMismatch).findByRole("button", { name: wt("NotSaved") });

  mismatchView = true;
  await act(() => cache.invalidateQueries({ queryKey: ["table-core", table.id], predicate: query => query.queryKey[4] === "skeleton" }));
  const alert = await screen.findByRole("alert");
  mismatchView = false;
  await user.click(within(alert).getByRole("button", { name: wt("Retry") }));

  const recoveredCell = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  expect(recoveredCell.textContent).toContain("Open draft");
  failInsert = false;
  await user.click(within(recoveredCell).getByRole("button", { name: wt("NotSaved") }));
  const retryPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(retryPopover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-saved-1")?.values.name).toBe("Open draft"));

  failInsert = true;
  await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Draft before New");
  const secondFailedCell = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  await within(secondFailedCell).findByRole("button", { name: wt("NotSaved") });

  failInsert = false;
  await user.click(screen.getByRole("button", { name: wt("NewRow") }));
  await waitFor(() => expect(rows.some(row => row.rowID === "r-saved-2")).toBe(true));
  await user.keyboard("Second row{Enter}");
  await waitFor(() => expect(rows.find(row => row.rowID === "r-saved-2")?.values.name).toBe("Second row"));

  const remainingFailedCell = screen.getByRole("gridcell", { name: /^Name · pending-/ });
  expect(remainingFailedCell.textContent).toContain("Draft before New");
  await user.click(within(remainingFailedCell).getByRole("button", { name: wt("NotSaved") }));
  const secondPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(secondPopover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-saved-3")?.values.name).toBe("Draft before New"));
});

it("shows WriteFailed while editing a refused insert and discards the failed row on Escape focusing the survivor", async () => {
  const user = userEvent.setup();
  const { rows } = setup([
    { rowID: "r-anchor", etag: "e1", values: { name: "Anchor" } },
    { rowID: "r-survivor", etag: "e2", values: { name: "Survivor" } },
  ]);
  const post = mockPost().getMockImplementation()!;
  let releaseRefusal!: () => void;
  const refusalGate = new Promise<void>(resolve => { releaseRefusal = resolve; });
  let insertStarted = false;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[] };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertStarted = true;
      await refusalGate;
      return ok({ status: "failed", items: [], error: { code: "not_found", message: "anchor row deleted" } });
    }
    return post(path, options);
  });

  const anchorCell = await screen.findByRole("gridcell", { name: "Name · r-anchor" });
  await user.hover(anchorCell);
  await user.click(within(anchorCell.closest("tr")!).getByRole("button", { name: "Row actions r-anchor" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Below") }));
  await waitFor(() => expect(insertStarted).toBe(true));
  const editor = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Name" });
  expect(document.activeElement).toBe(editor);
  await user.type(editor, "Draft entered before receipt");
  await act(async () => { releaseRefusal(); });

  const failure = await screen.findByRole("alert");
  expect(failure.textContent).toContain(wt("WriteFailed"));
  expect(editor.value).toBe("Draft entered before receipt");
  expect(document.activeElement).toBe(editor);

  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull());
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByRole("gridcell", { name: /^Name · pending-/ })).toBeNull();
  expect(screen.getByRole("gridcell", { name: "Name · r-survivor" }).getAttribute("aria-selected")).toBe("true");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  expect(document.activeElement).toBe(proxy);
  expect(proxy.getAttribute("aria-activedescendant")).toBe("table-cell-r-survivor-name");
  expect(rows.map(row => row.rowID)).toEqual(["r-anchor", "r-survivor"]);
});

it("preserves navigated Side Peek row in the origin column on close and falls back if filtered out", async () => {
  const user = userEvent.setup();
  const { rows, cache } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 20, score: 0.2 } },
    { rowID: "r3", etag: "e3", values: { name: "Gamma", amount: 30, score: 0.1 } },
  ], false, undefined, table => {
    table.defaultView.view.filter = { field: "amount", op: "gt", value: 5 };
  });
  await user.click(await screen.findByRole("gridcell", { name: "Amount · r1" }));
  fireEvent.contextMenu(screen.getByRole("gridcell", { name: "Amount · r1" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Details") }));
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name: "Alpha" });
  await user.click(peek.getByRole("button", { name: wt("NextRow") }));
  await peek.findByRole("button", { name: "Beta" });
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());
  expect(screen.getByRole("gridcell", { name: "Amount · r2" }).getAttribute("aria-selected")).toBe("true");

  fireEvent.contextMenu(screen.getByRole("gridcell", { name: "Amount · r2" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Details") }));
  await screen.findByRole("region", { name: wt("Details") });
  rows[1].values.amount = 1;
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: "Name · r2" })).toBeNull());
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  expect(proxy.getAttribute("aria-activedescendant")).not.toBe("table-cell-r2-amount");
  expect(screen.getByRole("gridcell", { name: "Amount · r1" }).getAttribute("aria-selected")).toBe("true");
});

it("does not drop rapid Shift+Enter insertions while an earlier insert is in flight", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const post = mockPost().getMockImplementation()!;
  const pendingInserts: { key: string; body: unknown; resolve: () => void }[] = [];
  let seq = 0;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      const id = `r-new-${++seq}`;
      const key = (options as { headers?: Record<string, string> }).headers?.["Idempotency-Key"] ?? "";
      await new Promise<void>(resolve => { pendingInserts.push({ key, body, resolve }); });
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, { rowID: id, etag: `e-${id}`, values: {} });
      return ok({ status: "committed", items: [{ action: "insert", rowID: id, etag: `e-${id}` }] });
    }
    return post(path, options);
  });

  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}First new{Enter}");
  await waitFor(() => expect(pendingInserts).toHaveLength(1));
  await user.keyboard("{Shift>}{Enter}{/Shift}Second new{Enter}");
  await waitFor(() => expect(pendingInserts).toHaveLength(2));
  expect(pendingInserts[0].key).not.toBe(pendingInserts[1].key);
  await act(async () => {
    pendingInserts[0].resolve();
    pendingInserts[1].resolve();
  });
  await waitFor(() => expect(rows.find(row => row.rowID === "r-new-1")?.values.name).toBe("First new"));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-new-2")?.values.name).toBe("Second new"));
});

it("preserves a typed draft when optimistic row creation fails, retries with the same idempotency key and payload, guards unload, and supports Discard", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const post = mockPost().getMockImplementation()!;
  const insertAttempts: { key: string; body: unknown }[] = [];
  let failInsert = true;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      const key = (options as { headers?: Record<string, string> }).headers?.["Idempotency-Key"] ?? "";
      insertAttempts.push({ key, body: JSON.parse(JSON.stringify(body)) });
      if (failInsert) throw new TypeError("service unreachable");
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, { rowID: "r-recovered", etag: "e-recovered", values: {} });
      return ok({ status: "committed", items: [{ action: "insert", rowID: "r-recovered", etag: "e-recovered" }] });
    }
    return post(path, options);
  });

  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Saved draft{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByRole("button", { name: wt("Retry") })).toBeTruthy();
  expect(within(popover).getByRole("button", { name: wt("Discard") })).toBeTruthy();
  const failedCell = screen.getByRole("gridcell", { name: /^Name · pending-/ });
  expect(failedCell.textContent).toContain("Saved draft");
  expect(within(failedCell).getByRole("button", { name: wt("NotSaved") })).toBeTruthy();

  const reloadEvent = new Event("morning:reload", { cancelable: true });
  await act(async () => { window.dispatchEvent(reloadEvent); });
  expect(reloadEvent.defaultPrevented).toBe(true);
  const leaveDialog = await screen.findByRole("alertdialog");
  await user.click(within(leaveDialog).getByRole("button", { name: wt("KeepEditing") }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

  failInsert = false;
  await user.click(within(failedCell).getByRole("button", { name: wt("NotSaved") }));
  const retryPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(retryPopover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-recovered")?.values.name).toBe("Saved draft"));
  expect(insertAttempts).toHaveLength(2);
  expect(insertAttempts[1]).toEqual(insertAttempts[0]);
  expect(insertAttempts[0].body).toMatchObject({ rows: [{}], position: { after: "r1" } });

  failInsert = true;
  await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Typed before fail");
  await waitFor(() => expect(insertAttempts).toHaveLength(3));
  await user.keyboard("{Enter}");
  const discardPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("Typed before fail");
  await user.click(within(discardPopover).getByRole("button", { name: wt("Discard") }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: /^Name · pending-/ })).toBeNull());
  expect(rows.some(row => row.values.name === "Typed before fail")).toBe(false);
});

it("resets full-row selection across view and table switches", async () => {
  const user = userEvent.setup();
  const tableA = structuredClone(tableFixture);
  tableA.defaultView.view.hidden = [];
  const tableB = structuredClone(tableFixture);
  tableB.id = "invoices";
  tableB.name = "Invoices";
  tableB.path = "/Invoices";
  tableB.defaultView.view.hidden = [];
  const followView = { ...structuredClone(tableA.defaultView), isDefault: false, viewETag: tableA.views[1].viewETag, queryRev: tableA.views[1].queryRev, view: { ...structuredClone(tableA.defaultView.view), id: "follow", name: "Follow-up" } };
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ width: 800, height: 600, top: 0, left: 0, right: 800, bottom: 600, x: 0, y: 0, toJSON: () => ({}) });
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    const params = (options as { params?: { path?: { id?: string; vid?: string } } })?.params?.path;
    if (String(path).endsWith("/{vid}") && params?.vid === "follow") return ok(followView);
    return ok(params?.id === "invoices" ? tableB : tableA);
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const params = (options as { params?: { path?: { id?: string } }; body: { rows?: string[]; fields: string[]; view?: string } });
    const active = params.params?.path?.id === "invoices" ? tableB : tableA;
    if (Array.isArray(params.body.rows)) {
      return ok({ kind: "exact", tableID: active.id, definitionETag: active.definitionETag, fields: fieldHeaders(active, params.body.fields), items: params.body.rows.map(id => ({ row: { rowID: id, etag: `e-${id}`, values: { name: `Row ${id}` } } })) });
    }
    return ok({ kind: "rows", tableID: active.id, definitionETag: active.definitionETag, viewID: params.body.view ?? "default", viewETag: params.body.view === "follow" ? followView.viewETag : active.defaultView.viewETag, queryRev: params.body.view === "follow" ? followView.queryRev : active.defaultView.queryRev, fields: fieldHeaders(active, params.body.fields), items: [{ rowID: "r1", etag: "e-r1", values: {} }, { rowID: "r2", etag: "e-r2", values: {} }], total: 2, pagination: { has_more_before: false, has_more_after: false } });
  });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000 } } });
  const { rerender } = render(<QueryClientProvider client={cache}><TableCoreGrid node={gridNode} /></QueryClientProvider>);
  await screen.findByText("Row r1");
  await user.click(screen.getByRole("button", { name: wt("SelectAllRows") }));
  expect(screen.getByText(/2 records · 2 selected/)).toBeTruthy();

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Follow-up" }).getAttribute("aria-selected")).toBe("true"));
  expect(screen.queryByText(/selected/)).toBeNull();

  rerender(<QueryClientProvider client={cache}><TableCoreGrid node={{ ...gridNode, id: "invoices", path: "/Invoices" }} /></QueryClientProvider>);
  await screen.findByRole("grid", { name: "Invoices" });
  expect(screen.queryByText(/selected/)).toBeNull();
});

it("starts editing from non-keydown proxy input without duplicating characters and clears proxy value", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r2" });
  await user.click(title);
  const proxy = screen.getByRole<HTMLTextAreaElement>("textbox", { name: wt("TableSelectionProxy") });
  fireEvent.input(proxy, { target: { value: "Dictated" } });
  expect(proxy.value).toBe("");
  const editor = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Name" });
  expect(editor.value).toBe("Dictated");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("Dictated"));
});

it("uses 180px default width for date fields with time, 130px for date-only fields, and injects 40px gutter width", async () => {
  setup([{ rowID: "r1", etag: "e1", values: { name: "Schedule", due: "2026-12-01", meeting: "2026-12-01T14:30:00Z" } }], false, undefined, table => {
    withKinds(table);
    table.fields = [
      table.fields[0],
      table.fields.find(field => field.id === "due")!,
      table.fields.find(field => field.id === "meeting")!,
    ];
    table.defaultView.view.fieldOrder = ["name", "due", "meeting"];
    table.defaultView.view.widths = {};
  });
  const grid = await screen.findByRole("grid");
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("var(--table-gutter-width) 260px 130px 180px");
  expect(grid.style.getPropertyValue("--table-gutter-width")).toBe("40px");
});

it("preserves in-flight optimistic inserts and cell writes across view switches while resetting old view selection", async () => {
  const user = userEvent.setup();
  const initialRows: Row[] = [
    { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 3, score: 0.25 } },
    { rowID: "r3", etag: "e3", values: { name: "Gamma", amount: 1, score: 0.1 } },
    { rowID: "r4", etag: "e4", values: { name: "Delta", amount: 4, score: 0.4 } },
    { rowID: "r5", etag: "e5", values: { name: "Epsilon", amount: 5, score: 0.9 } },
  ];
  const { rows, table } = setup(initialRows);
  const followView = {
    ...structuredClone(table.defaultView),
    isDefault: false,
    viewETag: table.views[1].viewETag,
    queryRev: table.views[1].queryRev,
    view: {
      ...structuredClone(table.defaultView.view),
      id: "follow",
      name: "Follow-up",
      hidden: ["score"],
    },
  };
  const baseGet = mockGet().getMockImplementation()!;
  mockGet().mockImplementation(async (path, options) => {
    const params = (options as { params?: { path?: { vid?: string } } })?.params?.path;
    if (String(path).endsWith("/{vid}") && params?.vid === "follow") return ok(followView);
    return baseGet(path, options);
  });
  let releaseInsert!: () => void;
  let insertStarted = false;
  const insertGate = new Promise<void>(resolve => { releaseInsert = resolve; });
  const basePost = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; fields?: string[]; view?: string; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertStarted = true;
      await insertGate;
      const created: Row = { rowID: "r-new-inflight", etag: "e-new", values: {} };
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, created);
      return ok({ status: "committed", items: [{ action: "insert", rowID: created.rowID, etag: created.etag }] });
    }
    if (!body.rows && body.view === "follow") {
      return ok({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        viewID: "follow",
        viewETag: followView.viewETag,
        queryRev: followView.queryRev,
        fields: fieldHeaders(table, body.fields ?? []),
        items: rows.map(row => ({ rowID: row.rowID, etag: row.etag, values: {} })),
        total: rows.length,
        pagination: { has_more_before: false, has_more_after: false },
      });
    }
    return basePost(path, options);
  });
  let releaseCellWrite!: () => void;
  let cellWriteHeld = false;
  const cellWriteGate = new Promise<void>(resolve => { releaseCellWrite = resolve; });
  const basePatch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: unknown) => {
    const body = (options as { body?: { updates?: { row: string; set?: Record<string, unknown> }[] } }).body;
    if (!cellWriteHeld && body?.updates?.some(update => update.row === "r1" && update.set?.name === "Updated Dune")) {
      cellWriteHeld = true;
      await cellWriteGate;
    }
    return basePatch(path, options);
  });

  await screen.findByText("Epsilon");
  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r1" }));
  const nameEditor = await screen.findByRole("textbox", { name: "Name" });
  await user.clear(nameEditor);
  await user.type(nameEditor, "Updated Dune{Enter}");
  await waitFor(() => expect(cellWriteHeld).toBe(true));

  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}In-flight across views{Enter}");
  await waitFor(() => expect(insertStarted).toBe(true));
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("In-flight across views");

  const viewACell = screen.getByRole("gridcell", { name: "Score · r5" });
  await user.click(viewACell);
  expect(viewACell.getAttribute("aria-selected")).toBe("true");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  expect(proxy.getAttribute("aria-activedescendant")).toBe("table-cell-r5-score");
  const viewport = screen.getByRole("grid").parentElement!;
  viewport.scrollTop = 180;
  viewport.scrollLeft = 95;
  expect(viewport.scrollTop).toBe(180);
  expect(viewport.scrollLeft).toBe(95);

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Follow-up" }).getAttribute("aria-selected")).toBe("true"));
  expect(viewport.scrollTop).toBe(0);
  expect(viewport.scrollLeft).toBe(0);
  expect(screen.queryByRole("gridcell", { name: "Score · r5" })).toBeNull();
  expect(screen.getAllByRole("gridcell").some(cell => cell.getAttribute("aria-selected") === "true")).toBe(false);
  expect(proxy.getAttribute("aria-activedescendant")).toBeNull();
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("In-flight across views");
  expect(screen.getByRole("gridcell", { name: "Name · r1" }).textContent).toContain("Updated Dune");

  await act(async () => {
    releaseInsert();
    releaseCellWrite();
  });
  await waitFor(() => expect(rows.find(row => row.rowID === "r-new-inflight")?.values.name).toBe("In-flight across views"));
  await waitFor(() => expect(rows.find(row => row.rowID === "r1")?.values.name).toBe("Updated Dune"));

  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Orders" }).getAttribute("aria-selected")).toBe("true"));
  expect(await screen.findByText("In-flight across views")).toBeTruthy();
  expect(screen.getByText("Updated Dune")).toBeTruthy();
});

it("preserves failed optimistic inserts for retry across view switches without committing abandoned drafts", async () => {
  const user = userEvent.setup();
  const { rows, writes, table } = setup();
  const followView = {
    ...structuredClone(table.defaultView),
    isDefault: false,
    viewETag: table.views[1].viewETag,
    queryRev: table.views[1].queryRev,
    view: {
      ...structuredClone(table.defaultView.view),
      id: "follow",
      name: "Follow-up",
      hidden: ["score"],
    },
  };
  const baseGet = mockGet().getMockImplementation()!;
  mockGet().mockImplementation(async (path, options) => {
    const params = (options as { params?: { path?: { vid?: string } } })?.params?.path;
    if (String(path).endsWith("/{vid}") && params?.vid === "follow") return ok(followView);
    return baseGet(path, options);
  });
  const insertKeys: string[] = [];
  let failInsert = true;
  const basePost = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; fields?: string[]; view?: string; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertKeys.push((options as { headers?: Record<string, string> }).headers?.["Idempotency-Key"] ?? "");
      if (failInsert) throw new TypeError("service unreachable");
      const created: Row = { rowID: "r-retried-after-switch", etag: "e-retried", values: {} };
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, created);
      return ok({ status: "committed", items: [{ action: "insert", rowID: created.rowID, etag: created.etag }] });
    }
    if (!body.rows && body.view === "follow") {
      return ok({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        viewID: "follow",
        viewETag: followView.viewETag,
        queryRev: followView.queryRev,
        fields: fieldHeaders(table, body.fields ?? []),
        items: rows.map(row => ({ rowID: row.rowID, etag: row.etag, values: {} })),
        total: rows.length,
        pagination: { has_more_before: false, has_more_after: false },
      });
    }
    return basePost(path, options);
  });

  await screen.findByText("Dune");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Failed across views{Enter}");
  const failedCell = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  await within(failedCell).findByRole("button", { name: wt("NotSaved") });
  expect(insertKeys).toHaveLength(1);

  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r3" }));
  const abandonedEditor = await screen.findByRole("textbox", { name: "Name" });
  await user.type(abandonedEditor, " abandoned draft");

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Follow-up" }).getAttribute("aria-selected")).toBe("true"));
  expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull();
  expect(writes).toEqual([]);

  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Orders" }).getAttribute("aria-selected")).toBe("true"));
  const preservedFailed = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  expect(preservedFailed.textContent).toContain("Failed across views");

  failInsert = false;
  await user.click(within(preservedFailed).getByRole("button", { name: wt("NotSaved") }));
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(popover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-retried-after-switch")?.values.name).toBe("Failed across views"));
  expect(insertKeys).toEqual([insertKeys[0], insertKeys[0]]);
});

it("applies overscroll-none to the grid scroller and immediately toggles frozen shadow without 60ms lag on clamped scroll", async () => {
  setup();
  const grid = await screen.findByRole("grid");
  const scroller = grid.parentElement!;
  expect(scroller.className).toContain("overscroll-none");

  Object.defineProperty(scroller, "scrollWidth", { value: 1200, configurable: true });
  Object.defineProperty(scroller, "clientWidth", { value: 500, configurable: true });
  Object.defineProperty(scroller, "scrollHeight", { value: 900, configurable: true });
  Object.defineProperty(scroller, "clientHeight", { value: 400, configurable: true });

  const frozenHeader = grid.querySelector<HTMLElement>('th[data-field="name"]')!;
  expect(frozenHeader.className).not.toContain("shadow-[");

  scroller.scrollLeft = -30;
  fireEvent.scroll(scroller);
  expect(frozenHeader.className).not.toContain("shadow-[");

  scroller.scrollLeft = 48;
  fireEvent.scroll(scroller);
  expect(frozenHeader.className).toContain("shadow-[");

  scroller.scrollLeft = 0;
  fireEvent.scroll(scroller);
  expect(frozenHeader.className).not.toContain("shadow-[");
});

it("excludes hidden fullTextSelected columns and sends only visible text.search clauses when visible full-text fields exist", async () => {
  const user = userEvent.setup();
  const h = setup(undefined, false, undefined, table => {
    table.fields[0].operators = ["text.search", "contains"];
    table.fields[0].fullTextEligible = true;
    table.fields[0].fullTextSelected = true;
    table.fields[1].operators = ["eq"];
    table.fields.push({
      ...table.fields[0],
      id: "summary",
      name: "Summary",
      fullTextEligible: false,
      fullTextSelected: false,
      operators: ["contains"],
    });
    table.fields.push({
      ...table.fields[0],
      id: "hidden_notes",
      name: "Hidden Notes",
      fullTextEligible: true,
      fullTextSelected: true,
      operators: ["text.search"],
    });
    table.fullText = ["name", "hidden_notes"];
    table.defaultView.view.fieldOrder = ["name", "amount", "summary", "hidden_notes", "score"];
    table.defaultView.view.hidden = ["hidden_notes", "score"];
  });

  await screen.findByText("Dune");
  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  const input = screen.getByRole("textbox", { name: wt("SearchTable") });
  await user.type(input, "12");
  await waitFor(() => expect(h.tableQueries.some(query => query.filter)).toBe(true));
  expect(h.tableQueries.at(-1)?.filter).toEqual({
    field: "name",
    op: "text.search",
    value: "12",
  });
});

it("mounts RecordPageDesigner directly inside the table section container without fixed positioning", async () => {
  const user = userEvent.setup();
  setup();
  await screen.findByText("Dune");

  const section = screen.getByRole("region", { name: "Orders" });
  const titleCell = screen.getByRole("gridcell", { name: "Name · r1" });
  await user.click(titleCell);
  await user.keyboard(" ");

  const peek = await screen.findByRole("region", { name: wt("Details") });
  await user.click(within(peek).getByRole("button", { name: wt("CustomizeRecordPage") }));

  const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
  expect(designer.parentElement).toBe(section);
  expect(peek.contains(designer)).toBe(false);
  const designerClasses = designer.className.split(/\s+/);
  expect(designerClasses).toContain("absolute");
  expect(designerClasses).toContain("inset-0");
  expect(designerClasses).not.toContain("fixed");
});
