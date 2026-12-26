import { act, cleanup, render } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, vi } from "vitest";
import { client } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import type { FieldInfo, Row, Table } from "@/lib/workspace-rows";
import type { Impact } from "@/lib/workspace-fields";
import { TableCoreGrid } from "../grid";

export const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;
export const okNode = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;
export const mockGet = () => vi.mocked(client.GET as (path: string, options: unknown) => Promise<never>);
export const mockPost = () => vi.mocked(client.POST as (path: string, options: { body: unknown; headers?: unknown }) => Promise<never>);
export const peopleTable = { ...tableFixture, id: "people", name: "People", fields: [tableFixture.fields[0], { ...tableFixture.fields[1], id: "team", name: "Team", kind: "text" }] };
export const people = [
  { rowID: "row_firstabc", etag: "a", values: { name: "Ada", team: "Engineering" } },
  { rowID: "row_lin", etag: "l", values: { name: "林晓", team: "Design" } },
  { rowID: "row_otherxyz", etag: "b", values: { name: "Ada", team: "Research" } },
];
export const projects = { id: "node_projects", path: "/Projects", kind: "directory" };
export const handbook = { id: "node_handbook", path: "/Projects/Design handbook.md", kind: "document" };

export function windowReply(
  table: Table,
  fields: string[],
  items: Row[],
  options: {
    viewID?: string;
    viewETag?: string;
    queryRev?: string;
    total?: number;
    offset?: number;
    hasMore?: boolean;
    nextOffset?: number;
    refs?: WorkspaceRefs;
  } = {},
) {
  const offset = options.offset ?? 0;
  const hasMore = options.hasMore ?? false;
  return ok({
    tableID: table.id,
    definitionETag: table.definitionETag,
    viewID: options.viewID ?? "default",
    viewETag: options.viewETag ?? table.defaultView.viewETag,
    queryRev: options.queryRev ?? table.defaultView.queryRev,
    fields: fieldHeaders(table, fields),
    ...(options.refs ? { refs: options.refs } : {}),
    items,
    total: options.total ?? items.length,
    offset,
    hasMore,
    ...(hasMore ? { nextOffset: options.nextOffset ?? offset + items.length } : {}),
  });
}

export function rowsReply(table: Table, body: { rows?: unknown; fields: string[] }) {
  const project = (values: Record<string, unknown>) =>
    Object.fromEntries(Object.entries(values).filter(([field]) => body.fields.includes(field)));
  if (Array.isArray(body.rows)) {
    return ok({
      kind: "exact",
      tableID: table.id,
      definitionETag: table.definitionETag,
      fields: fieldHeaders(table, body.fields),
      items: body.rows
        .filter((id): id is string => typeof id === "string")
        .map(id => ({ row: { rowID: id, etag: `e-${id}`, values: project({ name: "Dune", amount: 15, score: 0.5 }) } })),
    });
  }
  const items: Row[] = [
    { rowID: "r1", etag: "e1", values: project({ name: "Dune", amount: 15, score: 0.5 }) },
    { rowID: "r2", etag: "e2", values: project({ name: "", amount: 3, score: 0.25 }) },
    { rowID: "r3", etag: "e3", values: project({ name: "Later", amount: 1, score: 0.1 }) },
  ];
  return windowReply(table, body.fields, items, { viewID: "default", viewETag: "dv1", queryRev: "dq1", total: 3 });
}

export function setup(
  initial: Row[] = [
    { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "", amount: 3, score: 0.25 } },
    { rowID: "r3", etag: "e3", values: { name: "Later", amount: 1, score: 0.1 } },
  ],
  delayInsert = false,
  openRow?: (rowID: string) => void,
  configureTable?: (table: typeof tableFixture) => void,
  preview = false,
  initialRow?: string,
  pageSize = preview ? 10 : undefined,
  refs?: WorkspaceRefs,
  legacyRows = false,
) {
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
    const { params, body } = JSON.parse(JSON.stringify(options)) as { params: { path: { id: string } }; body: { aggregate?: unknown[]; rows?: (string | Record<string, unknown>)[]; fields: string[]; after?: string; offset?: number; limit: number; cellOnly?: boolean; includeMeta?: boolean; includeCount?: boolean; position?: { after?: string }; filter?: { field?: string; op?: string; value?: string }; view?: string } };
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
    if (legacyRows) {
      const start = body.after ? ordered.findIndex(row => row.rowID === body.after) + 1 : 0;
      const pageRows = ordered.slice(start, start + body.limit).map(row => ({ rowID: row.rowID, etag: row.etag, values: Object.fromEntries(Object.entries(row.values).filter(([key]) => body.fields.includes(key))) }));
      const after = start + body.limit < ordered.length ? pageRows.at(-1)?.rowID : undefined;
      return ok({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: "default", viewETag: table.defaultView.viewETag, queryRev: table.defaultView.queryRev, fields: fieldHeaders(table, body.fields), ...(refs ? { refs } : {}), items: pageRows, total: ordered.length, pagination: { has_more_before: start > 0, has_more_after: !!after, after_cursor: after } });
    }
    const start = typeof body.offset === "number" ? body.offset : 0;
    const pageRows = ordered.slice(start, start + body.limit).map(row => ({
      rowID: row.rowID,
      etag: row.etag,
      values: Object.fromEntries(Object.entries(row.values).filter(([key]) => body.fields.includes(key))),
    }));
    const hasMore = start + body.limit < ordered.length;
    return windowReply(table, body.fields, pageRows, {
      viewID: "default",
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      total: ordered.length,
      offset: start,
      hasMore,
      nextOffset: start + pageRows.length,
      refs,
    });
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

export function holdNextPeekRead() {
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

export function changeImpact(table: ReturnType<typeof setup>["table"], clearCount: number, fieldID = "amount", action = "convertField"): Impact {
  return {
    kind: "preview", action, tableID: table.id, path: table.path, definitionETag: table.definitionETag, tableETag: table.tableETag,
    fieldID, requiresClear: clearCount > 0, blockers: [], views: [], indexes: [], fullText: [], dependents: [], newOptions: [],
    samples: clearCount ? [{ rowID: "r1", before: "about 3h", afterMissing: true }] : [],
    counts: { rows: 50, missing: 0, null: 0, stored: 50, nonEmpty: 50, convertible: 39, unconvertible: clearCount, clearCount, takeoverCount: 0, affectedRows: clearCount },
  };
}

export function registerGridTestHooks() {
  beforeEach(() => chooseLocale("en"));
  afterEach(() => { cleanup(); vi.useRealTimers(); vi.restoreAllMocks(); chooseLocale(""); });
}

export const numberedRows = (count: number) => Array.from({ length: count }, (_, index) => ({ rowID: `order-${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}` } }));
export const countLabel = (count: string) => count === "1" ? wt("RecordCountOne") : formatMessage(wt("RecordCount"), { count });
export const loadedCountLabel = (loaded: string, total: string) => formatMessage(wt("RecordCountFiltered"), { loaded, total });

export function withOptions(table: typeof tableFixture) {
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

export function withKinds(table: typeof tableFixture) {
  const field = (id: string, name: string, kind: string, config = {}, writable = true) => ({ ...table.fields[1], id, name, kind, config, writable });
  table.fields = [table.fields[0], field("due", "Due", "date"), field("assignee", "Assignee", "relation", { table: "people" }),
    field("done", "Done", "checkbox"), field("brief", "Brief", "file"), field("updated", "Updated", "updatedAt", {}, false),
    field("site", "Website", "url"), field("meeting", "Meeting", "date", { withTime: true, timezone: "America/New_York" }),
    field("owners", "Owners", "relation", { table: "people", multiple: true })];
  table.defaultView.view.fieldOrder = table.fields.map(item => item.id);
}

export const refreshRows = async (cache: QueryClient) => act(async () => { await cache.refetchQueries({ queryKey: ["table-core"] }); });
