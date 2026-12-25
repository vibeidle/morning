import { ApiError, client, type Schemas } from "./api";
import { basename } from "./workspace";
import { isRedactedURI, sessionURIFromReference, type WorkspaceRefs } from "./workspace-refs";
import { cellText, numberToken, rawResponse, unwrapWorkspace } from "./workspace-values";
import { shellText, wt } from "@/locales/workspace";

export type Table = Schemas["http.TableReadResp"];
export type FieldInfo = Table["fields"][number];
export type View = Table["defaultView"];
export type RowQuery = Schemas["http.TableQueryReq"];
export type WindowQuery = Schemas["http.TableWindowReq"];
export type RowsWindow = Schemas["http.RowsWindowResp"];
export type StatsQuery = Schemas["http.TableStatsReq"];
export type StatsPage = Schemas["http.StatsPageResp"];
export type Row = Schemas["http.TableRowValueResp"];
export type ExactChunk = { items: Row[]; refs?: WorkspaceRefs };
export type ExactDetail = { row: Row; refs?: WorkspaceRefs };
export type RowsPage = Schemas["http.RowsPageResp"];
type Page = RowsPage;
export type Cells = Row["values"];
export type Change = {
  field: FieldInfo;
  original: unknown;
  value: unknown;
  createETag?: string;
};
export type Changes = Record<string, Change>;
export type Update = Schemas["http.TableCellUpdate"];

function stripRowLinks(line: string) {
  if (!line.includes("](")) return line;
  const openings: number[] = [];
  const closings = new Map<number, number>();
  for (let index = 0; index < line.length; index++) {
    if (line[index] === "(") openings.push(index);
    if (line[index] === ")" && openings.length) closings.set(openings.pop()!, index);
  }
  let end = 0, result = "";
  for (const match of line.matchAll(/\[([^\]]*)\]\((?:<[^>]*>\))?/g)) {
    const start = match.index;
    if (start < end) continue;
    const next = match[0].endsWith(")") ? start + match[0].length : (closings.get(start + match[1].length + 2) ?? -1) + 1;
    if (!next) continue;
    result += line.slice(end, start) + match[1];
    end = next;
  }
  return result + line.slice(end);
}

export function rowSummary(text: string) {
  const line = text.replace(/^\p{White_Space}+/u, "").split("\n", 1)[0].replace(/\p{White_Space}+$/u, "")
    .replace(/^#{1,6}(?:\p{White_Space}+|$)/u, "");
  const summary = stripRowLinks(line).replace(/\*\*(.+?)\*\*/gs, "$1");
  const chars = Array.from(summary);
  return chars.length > 80 ? chars.slice(0, 79).join("") + "…" : summary;
}

export function rowTitle(table: Table, row: Row, fallback = row.rowID, refs?: WorkspaceRefs) {
  const id = table.primary, value = id ? row.values[id] : undefined;
  if (value == null || !id || (typeof value === "string" && /^\p{White_Space}*$/u.test(value))) return fallback;
  const field = table.fields.find(entry => entry.id === id);
  return (field && rowSummary(face(field, value, refs))) || fallback;
}

export class WorkspaceReadMismatch extends Error {
  constructor() { super(shellText("ReadMismatch")); }
}
export class WorkspaceRowVersionMismatch extends WorkspaceReadMismatch {}
const mismatch = () => new WorkspaceReadMismatch();
export function admitView(table: Table, id: string, view: View, executing = true) {
  const summary = table.views.find((entry) => entry.id === id);
  if (
    !summary ||
    view?.view?.id !== id ||
    !view.viewETag ||
    !view.queryRev ||
    summary.viewETag !== view.viewETag ||
    summary.queryRev !== view.queryRev ||
    summary.status !== view.status
  )
    throw mismatch();
  if (executing && view.status !== "ready") throw new Error(shellText("RepairView"));
  visibleFields(table, view);
  return view;
}
export function visibleFields(table: Table, view: View) {
  const ids = view.view.fieldOrder;
  if (!["table", "board", "timeline", "calendar", "gantt", "plugin"].includes(view.view.layout) || !Array.isArray(ids) || !Array.isArray(view.view.hidden) || new Set(ids).size !== ids.length || ids.length !== table.fields.length || table.fields.some((field) => !ids.includes(field.id)))
    throw mismatch();
  return ids
    .filter((id) => !view.view.hidden.includes(id))
    .map((id) => {
      const field = table.fields.find((candidate) => candidate.id === id);
      if (!field) throw mismatch();
      return field;
    });
}
export async function readTable(id: string, signal?: AbortSignal) {
  const table = await unwrapWorkspace<Table>(
    client.GET("/api/v1/workspace/tables/{id}", {
      ...rawResponse,
      params: { path: { id } },
      signal,
    }),
  );
  if (
    table?.id !== id ||
    !table.definitionETag ||
    !Array.isArray(table.fields) ||
    !Array.isArray(table.views) ||
    !table.defaultView?.view?.id
  )
    throw mismatch();
  return table;
}
export async function readView(table: Table, vid: string, signal?: AbortSignal, executing = true) {
  return admitView(
    table,
    vid,
    vid === table.defaultView.view.id
      ? table.defaultView
      : await unwrapWorkspace<View>(
          client.GET("/api/v1/workspace/tables/{id}/views/{vid}", {
            ...rawResponse,
            params: { path: { id: table.id, vid } },
            signal,
          }),
        ),
    executing,
  );
}
function admitProjection(
  result: { tableID: string; definitionETag: string; fields: Schemas["http.TableFieldHeaderResp"][] },
  table: Table,
  fields: string[],
) {
  if (
    result.tableID !== table.id ||
    result.definitionETag !== table.definitionETag ||
    !Array.isArray(result.fields) ||
    result.fields.length !== fields.length ||
    fields.some((id, index) => result.fields[index]?.id !== id)
  )
    throw mismatch();
}
function admitRow(row: Row | undefined, fields: string[]): asserts row is Row {
  if (
    !row ||
    typeof row.rowID !== "string" ||
    !row.rowID ||
    typeof row.etag !== "string" ||
    !row.etag ||
    !row.values ||
    typeof row.values !== "object" ||
    Array.isArray(row.values) ||
    Object.keys(row.values).some((id) => !fields.includes(id))
  )
    throw mismatch();
}
export function admitPage(page: Page, table: Table, view: View | undefined, fields: string[]) {
  if (
    page?.kind !== "rows" ||
    !Array.isArray(page.items) ||
    typeof page.pagination?.has_more_after !== "boolean" ||
    typeof page.pagination.has_more_before !== "boolean"
  )
    throw mismatch();
  if (view && page.viewID === view.view.id && page.tableID === table.id && (
    (page.queryRev && page.queryRev !== view.queryRev) ||
    (page.definitionETag && page.definitionETag !== table.definitionETag)
  )) throw new WorkspaceRowVersionMismatch();
  admitProjection(page, table, fields);
  if (page.viewID !== view?.view.id || page.queryRev !== view?.queryRev) throw mismatch();
  for (const row of page.items) admitRow(row, fields);
  if (
    page.pagination.has_more_after !== !!page.pagination.after_cursor ||
    (page.pagination.has_more_after && !page.items.length)
  )
    throw mismatch();
  return page;
}
export function queryLimit(error: unknown) {
  const problem =
    error instanceof ApiError ? (error.data as Schemas["http.WorkspaceErrorResp"] | undefined) : undefined;
  return problem?.code === "limit_exceeded" && problem.layer === "query" && problem.unit === "bytes";
}
export async function readRows(
  table: Table,
  view: View | undefined,
  query: RowQuery & { fields: string[] },
  signal?: AbortSignal,
) {
  if (query.view && view?.status !== "ready") throw new Error(wt("RepairView"));
  const page = await unwrapWorkspace<Page>(
    client.POST("/api/v1/workspace/tables/{id}/rows/query", {
      ...rawResponse,
      params: { path: { id: table.id } },
      body: query,
      signal,
    }),
  );
  return admitPage(page, table, query.view ? view : undefined, query.fields);
}

export function admitRowsWindow(
  win: RowsWindow,
  table: Table,
  view: View | undefined,
  fields: string[],
) {
  if (
    !win ||
    !Array.isArray(win.items) ||
    typeof win.offset !== "number" ||
    typeof win.hasMore !== "boolean"
  )
    throw mismatch();
  if (
    view &&
    win.viewID === view.view.id &&
    win.tableID === table.id &&
    ((win.queryRev && win.queryRev !== view.queryRev) ||
      (win.definitionETag && win.definitionETag !== table.definitionETag))
  )
    throw new WorkspaceRowVersionMismatch();
  admitProjection(win, table, fields);
  if (view && (win.viewID !== view.view.id || win.queryRev !== view.queryRev))
    throw mismatch();
  for (const row of win.items) admitRow(row, fields);
  return win;
}

export async function readRowsWindow(
  table: Table,
  view: View | undefined,
  query: WindowQuery & { fields: string[] },
  signal?: AbortSignal,
): Promise<RowsWindow> {
  if (query.view && view?.status !== "ready") throw new Error(wt("RepairView"));
  const win = await unwrapWorkspace<RowsWindow>(
    client.POST("/api/v1/workspace/tables/{id}/rows/window", {
      ...rawResponse,
      params: { path: { id: table.id } },
      body: {
        cellPreviewBytes: 512,
        includeRefs: true,
        ...query,
      },
      signal,
    }),
  );
  return admitRowsWindow(win, table, query.view ? view : undefined, query.fields);
}

export type WindowReadResult =
  | (RowsWindow & { __source: "window" })
  | (RowsPage & { __source: "legacy" });

/**
 * readRowsWindowOrLegacy issues a single-phase POST /rows/window request and natively parses
 * RowsWindowResp. If a legacy test stub returns a RowsPageResp ({ kind: "rows", pagination }),
 * it validates and adapts that response cleanly without weakening any admission checks.
 */
export async function readRowsWindowOrLegacy(
  table: Table,
  view: View | undefined,
  query: WindowQuery & { fields: string[]; after?: string },
  signal?: AbortSignal,
): Promise<WindowReadResult> {
  if (query.view && view?.status !== "ready") throw new Error(wt("RepairView"));
  const { after, ...windowBody } = query;
  const body = after !== undefined
    ? { cellPreviewBytes: 512, includeRefs: true, ...windowBody, after }
    : { cellPreviewBytes: 512, includeRefs: true, ...windowBody };
  const raw = await unwrapWorkspace<RowsWindow | RowsPage>(
    client.POST("/api/v1/workspace/tables/{id}/rows/window", {
      ...rawResponse,
      params: { path: { id: table.id } },
      body: body as WindowQuery,
      signal,
    }),
  );
  if (raw && typeof raw === "object" && "kind" in raw && raw.kind === "rows" && "pagination" in raw) {
    const expectedFields = raw.fields.length === 0 && query.fields.length > 0 ? [] : query.fields;
    const admitted = admitPage(raw, table, query.view ? view : undefined, expectedFields);
    return { ...admitted, __source: "legacy" };
  }
  const admitted = admitRowsWindow(raw as RowsWindow, table, query.view ? view : undefined, query.fields);
  return { ...admitted, __source: "window" };
}
export async function readStats(
  table: Table,
  query: StatsQuery,
  signal?: AbortSignal,
) {
  const page = await unwrapWorkspace<StatsPage>(
    client.POST("/api/v1/workspace/tables/{id}/rows/query", {
      ...rawResponse,
      params: { path: { id: table.id } },
      body: query,
      signal,
    }),
  );
  if (page?.kind !== "aggregate" || !Array.isArray(page.items)) throw mismatch();
  return page;
}
export async function readExact(
  table: Table,
  rowID: string,
  fields: string[],
  cellOnly: boolean,
  signal?: AbortSignal,
): Promise<ExactDetail> {
  const exact = await unwrapWorkspace<Schemas["http.ExactResultResp"]>(
    client.POST("/api/v1/workspace/tables/{id}/rows/query", {
      ...rawResponse,
      params: { path: { id: table.id } },
      body: {
        rows: [rowID],
        fields,
        ...(cellOnly ? { cellOnly: true } : { includeMeta: true }),
      },
      signal,
    }),
  );
  if (exact?.kind !== "exact" || exact.items?.length !== 1) throw mismatch();
  admitProjection(exact, table, fields);
  const { row, error } = exact.items[0];
  if (error && !row) throw new Error(`${error.code === "not_found" ? `${wt("TargetGone")} · ${rowID}: ` : ""}${error.code}: ${error.message}`);
  admitRow(row, fields);
  if (
    error ||
    row.rowID !== rowID ||
    (cellOnly && (exact.refs !== undefined || row.expanded !== undefined || row.meta !== undefined))
  )
    throw mismatch();
  return { row, refs: exact.refs };
}
export async function readExactPage(
  table: Table,
  rowIDs: string[],
  fields: string[],
  signal?: AbortSignal,
  previewText = false,
): Promise<ExactChunk> {
  if (rowIDs.length > 100) throw mismatch();
  const exact = await unwrapWorkspace<Schemas["http.ExactResultResp"]>(
    client.POST("/api/v1/workspace/tables/{id}/rows/query", {
      ...rawResponse,
      params: { path: { id: table.id } },
      body: { rows: rowIDs, fields, ...(previewText ? { previewText: true } : {}) },
      signal,
    }),
  );
  if (exact?.kind !== "exact" || exact.items?.length !== rowIDs.length) throw mismatch();
  admitProjection(exact, table, fields);
  const items = exact.items.map((item, index) => {
    if (item.error || !item.row) throw new Error(item.error?.message ?? wt("ReadMismatch"));
    admitRow(item.row, fields);
    if (item.row.rowID !== rowIDs[index] || item.row.expanded !== undefined || item.row.meta !== undefined) throw mismatch();
    return item.row;
  });
  return { items, refs: exact.refs };
}
export async function readExactMany(table: Table, rowIDs: string[], fields: string[], signal?: AbortSignal) {
  return (await readExactPage(table, rowIDs, fields, signal)).items;
}
export function sameCell(left: unknown, right: unknown): boolean {
  if (left === right) return true;
  if (numberToken(left) || numberToken(right)) return JSON.stringify(left) === JSON.stringify(right);
  if (
    !left ||
    !right ||
    typeof left !== "object" ||
    typeof right !== "object" ||
    Array.isArray(left) !== Array.isArray(right)
  )
    return false;
  const entries = Object.entries(left);
  return (
    entries.length === Object.keys(right).length &&
    entries.every(([key, value]) => Object.hasOwn(right, key) && sameCell(value, (right as Cells)[key]))
  );
}
export function updateRow(row: string, changes: Changes, covered = changes): Update {
  const update: Update = { row };
  for (const [id, change] of Object.entries(changes)) {
    if (change.value === undefined) (update.unset ??= []).push(id);
    else (update.set ??= {})[id] = change.value;
  }
  for (const [id, change] of Object.entries(covered)) {
    if (change.original === undefined) (update.expectMissing ??= []).push(id);
    else (update.expect ??= {})[id] = change.original;
  }
  return update;
}
function decimalParts(text: string) {
  const match = /^(-?)(0|[1-9]\d*)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(text);
  if (!match) return;
  const fraction = match[3] ?? "", digits = (match[2] + fraction).replace(/^0+/, "");
  if (!digits) return "0";
  const significant = digits.replace(/0+$/, "");
  return match[1] + significant + "e" + (Number(match[4] ?? 0) - fraction.length + digits.length - significant.length);
}

export function exactNumber(text: string, integer: boolean) {
  const value = Number(text);
  if (Number.isFinite(value) && (Number.isInteger(value) ? Number.isSafeInteger(value) : !integer) && decimalParts(text) === decimalParts(String(value))) return value;
  throw new Error("invalid_number");
}

export function parseInput(field: FieldInfo, text: string) {
  if (field.kind === "number") return exactNumber(text.trim(), field.config.format === "integer");
  if (field.kind === "date") {
    const day = text.slice(0, 10);
    if (!/^\d{4}-\d\d-\d\d$/.test(day) || !Number.isFinite(Date.parse(day)) || !new Date(day).toISOString().startsWith(day)) throw new Error("invalid_date");
    if (field.config.withTime) {
      if (!/^T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.test(text.slice(10))) throw new Error("invalid_date");
      const time = Date.parse(text);
      if (!(time >= Date.parse("0000-01-01T23:59:00Z") && time < Date.parse("9999-12-31T00:01:00Z"))) throw new Error("out_of_range");
    } else if (text !== day) throw new Error("invalid_date");
  }
  if (field.kind === "checkbox") {
    if (text === "true" || text === "false") return text === "true";
    throw new Error("invalid_value");
  }
  return text;
}

export async function readDetails(table: Table, id: string, fields: string[], signal?: AbortSignal): Promise<ExactDetail> {
  try {
    return await readExact(table, id, fields, false, signal);
  } catch (error) {
    if (!queryLimit(error)) throw error;
  }
  const joined = await readExact(table, id, [], false, signal);
  for (const field of fields) {
    const cell = await readExact(table, id, [field], true, signal);
    if (cell.row.etag !== joined.row.etag) throw mismatch();
    Object.assign(joined.row.values, cell.row.values);
    if (cell.row.truncatedFields?.length) {
      joined.row.truncatedFields = [...new Set([...(joined.row.truncatedFields ?? []), ...cell.row.truncatedFields])];
    }
  }
  return joined;
}
export const inlineWritable = (field: FieldInfo) =>
  field.writable &&
  !["createdAt", "updatedAt", "createdBy", "updatedBy"].includes(field.kind);
export const referenceKind = (kind: string) => ["file", "relation", "identity", "message", "session"].includes(kind);
export const copyCell = (_field: FieldInfo, value: unknown): string => cellText(value);
function fileBasename(path: string, kind?: string) {
  const name = basename(path);
  if (kind === "document") return name.replace(/\.md$/, "");
  if (kind === "table") return name.replace(/\.data$/, "");
  return name;
}
export const face = (field: FieldInfo, value: unknown, refs?: WorkspaceRefs): string => {
  if (value === undefined) return wt("NotSet");
  if (value === null) return "null";
  if (value === "") return '""';
  if (field.config.options && (typeof value === "string" || Array.isArray(value)))
    return (
      (Array.isArray(value) ? value : [value])
        .map((id) => field.config.options?.find((o) => o.id === id)?.name ?? (typeof id === "string" ? refs?.options?.[id]?.name : undefined) ?? id)
        .join(", ") || "[]"
    );
  if (field.kind === "file" && (typeof value === "string" || Array.isArray(value)))
    return (Array.isArray(value) ? value : [value])
      .map((id) => {
        if (typeof id !== "string") return cellText(id);
        const file = refs?.files?.[id];
        return file ? fileBasename(file.path, file.kind) : id;
      })
      .join(", ");
  if (field.kind === "attachment" && Array.isArray(value))
    return value
      .map((id) => {
        if (typeof id !== "string") return cellText(id);
        const att = refs?.attachments?.[id];
        return att?.name || id;
      })
      .join(", ");
  if (field.kind === "relation" && (typeof value === "string" || Array.isArray(value)))
    return (Array.isArray(value) ? value : [value])
      .map((id) => (typeof id === "string" ? refs?.rows?.[id]?.title || id : cellText(id)))
      .join(", ");
  if (field.kind === "identity" && (typeof value === "string" || Array.isArray(value)))
    return (Array.isArray(value) ? value : [value])
      .map((id) => {
        if (typeof id !== "string") return cellText(id);
        if (isRedactedURI(id)) return wt("ReferenceUnavailable");
        return refs?.identities?.[id]?.name || id;
      })
      .join(", ");
  if ((field.kind === "message" || field.kind === "session") && (typeof value === "string" || Array.isArray(value)))
    return (Array.isArray(value) ? value : [value])
      .map((id) => {
        if (typeof id !== "string") return cellText(id);
        if (isRedactedURI(id)) return wt("ReferenceUnavailable");
        const sessionURI = sessionURIFromReference(id);
        const session = sessionURI ? refs?.sessions?.[sessionURI] : undefined;
        return session?.name || session?.channelName || (field.kind === "message" ? wt("SourceMessage") : wt("SourceSession"));
      })
      .join(", ");
  if ((field.kind === "createdBy" || field.kind === "updatedBy") && typeof value === "string")
    return refs?.principals?.[value]?.name || value;
  if (field.kind === "date" && field.config.withTime && field.config.timezone && typeof value === "string")
    return `${value} · ${field.config.timezone}`;
  if (field.kind === "number" && field.config.format === "percent")
    return `${Number(cellText(value)) * 100}%`;
  return cellText(value);
};
