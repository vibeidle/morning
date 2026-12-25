import { assertEnvelopeOK, client, isPlainObject, jsonObject, type Schemas } from "../../api";
import { pt } from "@/locales/plugins";
import { requestPluginActionConfirm } from "../confirm";
import {
  BridgeCodeError,
  collectPageAllowedTableIDs,
  extractApiError,
  hasPluginPermission,
  isArrayBufferLike,
  isDatabasePluginSlot,
  TRANSFER_THRESHOLD_BYTES,
  viewKVScope,
  type BridgeOpContext,
  type BridgeOpHandler,
  type TransferableEnvelopeResult,
} from "../types";
import {
  assertContextRevision,
  FORBIDDEN_IDENTITY_KEYS,
  parseExpectedRevision,
  resolveTargetChannelID,
  templatePathParams,
  validateObjectShape,
} from "../validators";

export interface HttpErrorPolicy {
  readonly on409StaleUpdate: boolean;
  readonly on401UpstreamPassthrough: boolean;
  readonly on404WithoutDataFailClosed: boolean;
}

/** Declarative 401/409/404 route policy table shared by http & files ops. */
export function resolveErrorPolicy(
  op: MorningViewBridgeOp,
  payload: Record<string, unknown>,
  targetKind: "plugin" | "channel",
): HttpErrorPolicy {
  const kind = typeof payload.kind === "string" ? payload.kind : "";
  const action = typeof payload.action === "string" ? payload.action : "";
  const isPluginCall = op === "http" && kind === "call" && targetKind === "plugin";
  const isChannelScoped =
    targetKind === "channel" ||
    (op === "http" && (kind === "api.get" || kind === "api.post")) ||
    (op === "files" && (action === "get" || action === "save"));
  return { on409StaleUpdate: isPluginCall, on401UpstreamPassthrough: isChannelScoped, on404WithoutDataFailClosed: isPluginCall };
}

const textDecoder = typeof TextDecoder === "function" ? new TextDecoder() : null;
const OK_ENVELOPE_PREFIX = /^\s*\{\s*"code"\s*:\s*"ok"\s*,/;
type HttpMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
type RawClientCall = (url: string, init: Record<string, unknown>) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

function decodeBufferJSON(buf: ArrayBuffer): unknown {
  return JSON.parse(textDecoder ? textDecoder.decode(buf) : String.fromCharCode(...new Uint8Array(buf)));
}

async function callHttp(
  method: HttpMethod,
  url: string,
  ctx: BridgeOpContext,
  extra: Record<string, unknown>,
  opts?: { wrapData?: boolean; unwrapOutput?: boolean },
): Promise<unknown | TransferableEnvelopeResult> {
  const fn = client[method] as unknown as RawClientCall;
  const { response, data: rawData, error } = await fn(url, {
    ...extra,
    headers: ctx.viewHeaders(),
    parseAs: "arrayBuffer",
    ...(ctx.signal ? { signal: ctx.signal } : {}),
  });
  if (!response.ok || error !== undefined) {
    let errBody = error;
    if (isArrayBufferLike(errBody)) { try { errBody = decodeBufferJSON(errBody); } catch { errBody = undefined; } }
    throw extractApiError(response, errBody);
  }
  const source = response.headers.get("X-Morning-Source") === "backup" ? ("backup" as const) : undefined;
  let data = rawData;
  if (isArrayBufferLike(data)) {
    if (data.byteLength > TRANSFER_THRESHOLD_BYTES && textDecoder) {
      const head = textDecoder.decode(new Uint8Array(data, 0, Math.min(64, data.byteLength)));
      if (OK_ENVELOPE_PREFIX.test(head)) {
        return {
          __transfer: "json-envelope",
          buffer: data,
          ...(opts?.wrapData ? { wrapData: true } : {}),
          ...(source ? { source } : {}),
          ...(opts?.unwrapOutput ? { unwrapOutput: true } : {}),
        };
      }
    }
    data = decodeBufferJSON(data);
  }
  let payload = assertEnvelopeOK<unknown>(response, data);
  if (opts?.unwrapOutput) {
    const rawOut = isPlainObject(payload) && typeof payload.output === "string" ? payload.output : "";
    try { payload = JSON.parse(rawOut); } catch { payload = rawOut; }
  }
  return opts?.wrapData ? (source ? { data: payload, source } : { data: payload }) : payload;
}

function hasEncodedTraversal(raw: string): boolean {
  if (raw.includes("..") || raw.includes("\\") || /[\u0000-\u001f\u007f]/.test(raw)) return true;
  let current = raw;
  for (let i = 0; i < 3; i += 1) {
    let decoded: string;
    try {
      decoded = decodeURIComponent(current);
    } catch {
      return true;
    }
    if (decoded.includes("..") || decoded.includes("\\") || /[\u0000-\u001f\u007f]/.test(decoded)) return true;
    if (decoded === current) break;
    current = decoded;
  }
  return false;
}

function normalizeRequestPath(rawPath: unknown): string {
  if (typeof rawPath !== "string" || !rawPath.startsWith("/")) {
    throw new Error(pt("UnsupportedOpError"));
  }
  if (rawPath.startsWith("//") || rawPath.includes("?") || rawPath.includes("#") || hasEncodedTraversal(rawPath)) {
    throw new Error(pt("UnsupportedOpError"));
  }
  let parsed: URL;
  try {
    parsed = new URL(rawPath, "https://morning.local");
  } catch {
    throw new Error(pt("UnsupportedOpError"));
  }
  if (parsed.origin !== "https://morning.local" || !parsed.pathname.startsWith("/api/v1/") || hasEncodedTraversal(parsed.pathname)) {
    throw new Error(pt("UnsupportedOpError"));
  }
  return parsed.pathname;
}

function summarizeJSONPayload(value: unknown, maxLen = 600): string {
  let raw: string;
  try {
    raw = JSON.stringify(value);
  } catch {
    raw = String(value);
  }
  if (!raw) return "{}";
  return raw.length > maxLen ? `${raw.slice(0, maxLen)}…` : raw;
}

function formatMediaSummary(mediaList: unknown[]): string {
  const labels = mediaList.map((raw) => {
    if (!isPlainObject(raw)) return summarizeJSONPayload(raw, 120);
    const name = typeof raw.name === "string" && raw.name.trim() ? raw.name.trim() : "";
    const type = typeof raw.type === "string" && raw.type.trim() ? raw.type.trim() : "";
    const url = typeof raw.url === "string" && raw.url.trim() ? raw.url.trim() : "";
    if (name && type) return `${name} (${type})`;
    if (name) return name;
    if (type && url) return `${type}: ${url}`;
    if (url) return url;
    if (type) return type;
    return summarizeJSONPayload(raw, 120);
  });
  return `[media: ${labels.join(", ")}]`;
}

function formatMentionsSummary(mentionsList: unknown[]): string {
  const labels = mentionsList.map((raw) => {
    if (!isPlainObject(raw)) return summarizeJSONPayload(raw, 80);
    if (raw.all === true) return "@all";
    const name = typeof raw.name === "string" && raw.name.trim() ? raw.name.trim() : "";
    const contactID =
      typeof raw.contactID === "string" && raw.contactID.trim()
        ? raw.contactID.trim()
        : typeof raw.id === "string" && raw.id.trim()
          ? raw.id.trim()
          : "";
    if (name) return `@${name}`;
    if (contactID) return `@${contactID}`;
    return summarizeJSONPayload(raw, 80);
  });
  return `mentions: ${labels.join(", ")}`;
}

function formatSendContentItem(item: unknown): string {
  if (!isPlainObject(item)) return summarizeJSONPayload(item, 300);
  const type = typeof item.type === "string" && item.type.trim() ? item.type.trim() : "";
  const content = typeof item.content === "string" ? item.content.trim() : "";
  const media = Array.isArray(item.media) && item.media.length > 0 ? formatMediaSummary(item.media) : "";
  const mentions = Array.isArray(item.mentions) && item.mentions.length > 0 ? formatMentionsSummary(item.mentions) : "";
  const replyTo = typeof item.replyToMessageID === "string" && item.replyToMessageID.trim() ? `(reply to ${item.replyToMessageID.trim()})` : "";
  const parts: string[] = [];
  if (content) parts.push(content);
  if (media) parts.push(media);
  if (mentions) parts.push(mentions);
  if (replyTo) parts.push(replyTo);
  if (parts.length === 0) {
    return summarizeJSONPayload(item, 300);
  }
  const summary = parts.join(" ");
  return type && type !== "text" ? `[${type}] ${summary}` : summary;
}

function extractMessageConfirmDetails(body: unknown): { sessionID?: string; text: string } {
  if (!isPlainObject(body)) {
    return { text: summarizeJSONPayload(body ?? {}) };
  }
  const sessionID =
    typeof body.sessionID === "string" && body.sessionID.trim()
      ? body.sessionID.trim()
      : typeof body.sessionId === "string" && body.sessionId.trim()
        ? body.sessionId.trim()
        : undefined;
  if (Array.isArray(body.contents) && body.contents.length > 0) {
    const formatted = body.contents.map((item, index) => {
      const line = formatSendContentItem(item);
      return body.contents && Array.isArray(body.contents) && body.contents.length > 1 ? `${index + 1}. ${line}` : line;
    });
    const combined = formatted.join("\n").trim();
    if (combined) {
      return { sessionID, text: combined };
    }
  }
  for (const key of ["content", "text", "message"] as const) {
    const val = body[key];
    if (typeof val === "string" && val.trim()) {
      return { sessionID, text: val };
    }
  }
  return { sessionID, text: summarizeJSONPayload(body) };
}

function detectBulkRowDelete(body: unknown): { isBulk: boolean; rowCount?: number; filterSummary?: string } {
  if (!isPlainObject(body)) {
    return { isBulk: true, filterSummary: "bulk delete" };
  }
  if (body.filter !== undefined && body.filter !== null) {
    return { isBulk: true, filterSummary: JSON.stringify(body.filter) };
  }
  if (body.where !== undefined && body.where !== null) {
    return { isBulk: true, filterSummary: JSON.stringify(body.where) };
  }
  for (const key of ["rowIDs", "ids", "rows"] as const) {
    const val = body[key];
    if (Array.isArray(val) && val.length > 1) {
      return { isBulk: true, rowCount: val.length };
    }
  }
  return { isBulk: false };
}

async function confirmPluginSendMessage(
  pluginName: string,
  channelID: string,
  body: unknown,
  signal?: AbortSignal,
): Promise<void> {
  const { sessionID, text } = extractMessageConfirmDetails(body);
  const confirmed = await requestPluginActionConfirm(
    { kind: "send_message", pluginName, channelID, sessionID, text },
    signal,
  );
  if (!confirmed) {
    throw new BridgeCodeError("canceled", pt("ViewActionCanceled"));
  }
}

async function confirmPluginBulkDelete(
  pluginName: string,
  tableID: string,
  body: unknown,
  signal?: AbortSignal,
): Promise<void> {
  const bulk = detectBulkRowDelete(body);
  if (!bulk.isBulk) return;
  const confirmed = await requestPluginActionConfirm(
    {
      kind: "bulk_delete_rows",
      pluginName,
      tableID,
      ...(bulk.rowCount !== undefined ? { rowCount: bulk.rowCount } : {}),
      ...(bulk.filterSummary !== undefined ? { filterSummary: bulk.filterSummary } : {}),
    },
    signal,
  );
  if (!confirmed) {
    throw new BridgeCodeError("canceled", pt("ViewActionCanceled"));
  }
}

function validateChannelPath(rawPath: unknown, allowEmpty: boolean): string {
  if (typeof rawPath !== "string") throw new Error(pt("UnsupportedOpError"));
  if (rawPath === "") { if (allowEmpty) return ""; throw new Error(pt("UnsupportedOpError")); }
  if (!rawPath.startsWith("/") || rawPath.startsWith("//") || rawPath.startsWith("/api/") || rawPath.includes("?") || rawPath.includes("#") || hasEncodedTraversal(rawPath)) {
    throw new Error(pt("UnsupportedOpError"));
  }
  return rawPath;
}

function serializeQueryParams(input: unknown): Record<string, string | number | boolean> | undefined {
  if (input === undefined) return undefined;
  if (!isPlainObject(input)) throw new Error("Query params must be a plain object.");
  const out: Record<string, string | number | boolean> = {};
  for (const [k, v] of Object.entries(input)) {
    if (v === undefined || v === null) continue;
    if (isPlainObject(v)) out[k] = JSON.stringify(v);
    else if (typeof v === "string" || typeof v === "number" || typeof v === "boolean") out[k] = v;
    else throw new Error(`Invalid query parameter value: ${k}`);
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

function assertTableScope(data: Record<string, unknown>, ctx: BridgeOpContext, requireWrite: boolean): string {
  const live = ctx.live();
  const hostAllowed = live.options?.allowedTableIDs;
  const reqID = Object.hasOwn(data, "tableID") && data.tableID !== undefined
    ? (typeof data.tableID === "string" ? data.tableID.trim() : "")
    : live.context.tableID;
  if (ctx.instance.target.kind !== "plugin" || !reqID) {
    throw new BridgeCodeError("forbidden_table_scope", "Table access is restricted to the host-bound allowedTableIDs scope.", 403);
  }
  if (live.context.slot === "page") {
    const pageAllowed = collectPageAllowedTableIDs(live.context, hostAllowed);
    const isOwnTemplate = Boolean(
      live.context.pluginTemplates &&
      typeof live.context.pluginTemplates === "object" &&
      Object.values(live.context.pluginTemplates).includes(reqID),
    );
    const hasLibRead = hasPluginPermission(live.context, "library.read");
    const hasLibWrite = hasPluginPermission(live.context, "library.write");
    if (!hasLibRead && !pageAllowed.includes(reqID)) {
      throw new BridgeCodeError("forbidden_table_scope", "Table access requires library.read permission or bound or template tables.", 403);
    }
    if (requireWrite) {
      const slotBlocked = live.context.isAdmin === false || live.context.canWrite === false || live.options?.allowTableWrite === false;
      const permBlocked = live.context.pluginPermissions !== undefined && !hasLibWrite && !isOwnTemplate;
      if (slotBlocked || permBlocked) {
        throw new BridgeCodeError("forbidden_table_write", "Table mutations require library.write permission (or an own template table) in a writable slot.", 403);
      }
    }
    return reqID;
  }
  if (!isDatabasePluginSlot(live.context.slot) || !Array.isArray(hostAllowed) || !hostAllowed.includes(reqID)) {
    throw new BridgeCodeError("forbidden_table_scope", "Table access is restricted to the host-bound allowedTableIDs scope.", 403);
  }
  if (requireWrite && (live.context.isAdmin !== true || live.context.slot === "dashboard.widget" || live.options?.allowTableWrite !== true)) {
    throw new BridgeCodeError("forbidden_table_write", "Table mutations are not permitted in this plugin slot.", 403);
  }
  return reqID;
}

export const httpOp: BridgeOpHandler = async (data, ctx) => {
  const kind = typeof data.kind === "string" ? data.kind : "";
  const live = ctx.live();
  const target = ctx.instance.target;

  if (kind === "api.get") {
    const rawPath = validateChannelPath(data.path, true);
    const options = validateObjectShape(data.options, { typeError: "API options must be a plain object.", allowedKeys: ["path", "query"], allowChannelID: target.kind === "plugin" });
    const channelID = resolveTargetChannelID(target, options?.channelID, live.context);
    const pathParams = templatePathParams(rawPath);
    const inputPath = validateObjectShape(options?.path, { typeError: "Path params must be a plain object.", allowedKeys: pathParams, forbiddenKeys: FORBIDDEN_IDENTITY_KEYS });
    const path: Record<string, string> = { channelID };
    for (const name of pathParams) {
      const raw = inputPath?.[name];
      if (typeof raw !== "string" || !raw) throw new Error(`Missing required parameter: ${name}`);
      path[name] = raw;
    }
    const query = serializeQueryParams(options?.query);
    return callHttp("GET", `/api/v1/channels/{channelID}${rawPath}`, ctx, { params: query ? { path, query } : { path } }, { wrapData: true });
  }

  if (kind === "api.post") {
    const rawPath = validateChannelPath(data.path, false);
    const options = validateObjectShape(data.options, { typeError: "API options must be a plain object.", allowedKeys: ["body", "contextRevision"], allowChannelID: target.kind === "plugin" });
    assertContextRevision(options?.contextRevision, live.context.contextRevision);
    const channelID = resolveTargetChannelID(target, options?.channelID, live.context);
    const rawBody = validateObjectShape(options?.body, { typeError: "Request body must be a plain object.", forbiddenKeys: FORBIDDEN_IDENTITY_KEYS });
    if (rawPath === "/messages" && !rawBody) throw new Error("Request body is required.");
    const body = rawPath === "/messages" ? { ...rawBody, stream: false } : rawPath === "/sync" ? { refresh: Boolean(rawBody?.refresh) } : (rawBody ?? {});
    if (target.kind === "plugin" && rawPath === "/messages") {
      await confirmPluginSendMessage(target.name, channelID, body, ctx.signal);
    }
    return callHttp("POST", `/api/v1/channels/{channelID}${rawPath}`, ctx, { params: { path: { channelID } }, body }, { wrapData: true });
  }

  if (kind === "call") {
    if (typeof data.name !== "string" || !data.name) throw new Error(pt("MissingOpNameError"));
    if (target.kind === "plugin") {
      return callHttp(
        "POST", "/api/v1/views/plugin/{name}/call", ctx,
        { params: { path: { name: target.name } }, body: { name: data.name, args: data.args ?? {}, ...(target.reference ? { reference: target.reference } : {}) } },
        { unwrapOutput: true },
      );
    }
    return callHttp("POST", "/api/v1/views/channel/{channelID}/call", ctx, {
      params: { path: { channelID: target.channelID } },
      body: { name: data.name, args: jsonObject(isPlainObject(data.args) ? data.args : {}) },
    });
  }

  if (kind === "kv.get" || kind === "kv.list" || kind === "kv.set" || kind === "kv.patch" || kind === "kv.delete") {
    const scope = viewKVScope(target, live.options?.viewerKey, live.context.isAdmin);
    if (kind === "kv.get") {
      if (data.key !== undefined && typeof data.key !== "string") throw new Error(pt("InvalidKVKeyError"));
      return callHttp("GET", "/api/v1/views/kv", ctx, { params: { query: data.key !== undefined ? { scope, key: data.key } : { scope } } });
    }
    if (kind === "kv.list") {
      const opts = validateObjectShape(data.options, {
        typeError: "KV list options must be a plain object.",
        allowedKeys: ["prefix", "limit", "cursor"],
        forbiddenKeys: FORBIDDEN_IDENTITY_KEYS,
      });
      const query: Record<string, string | number> = { scope };
      if (opts?.prefix !== undefined) {
        if (typeof opts.prefix !== "string") throw new Error("KV prefix must be a string.");
        if (opts.prefix) query.prefix = opts.prefix;
      }
      if (opts?.cursor !== undefined) {
        if (typeof opts.cursor !== "string") throw new Error("KV cursor must be a string.");
        if (opts.cursor) query.cursor = opts.cursor;
      }
      if (opts?.limit !== undefined) {
        if (typeof opts.limit !== "number" || !Number.isInteger(opts.limit) || opts.limit < 1 || opts.limit > 1000) {
          throw new Error("KV limit must be an integer between 1 and 1000.");
        }
        query.limit = opts.limit;
      }
      return callHttp("GET", "/api/v1/views/kv", ctx, { params: { query } });
    }
    if (kind === "kv.patch") {
      if (!Array.isArray(data.ops) || data.ops.length === 0 || data.ops.length > 200) {
        throw new Error("KV patch ops must contain between 1 and 200 operations.");
      }
      const ops = data.ops.map((rawOp) => {
        const op = validateObjectShape(rawOp, {
          required: true,
          typeError: "Each KV patch op must be a plain object.",
          allowedKeys: ["op", "key", "value", "expectedRevision"],
          forbiddenKeys: FORBIDDEN_IDENTITY_KEYS,
        })!;
        if (typeof op.key !== "string" || !op.key) throw new Error(pt("InvalidKVKeyError"));
        const opKind = op.op === undefined ? "set" : op.op;
        if (opKind !== "set" && opKind !== "delete") throw new Error("KV patch op must be set or delete.");
        if (opKind === "set" && typeof op.value !== "string") throw new Error(pt("InvalidKVValueError"));
        return {
          op: opKind,
          key: op.key,
          ...(opKind === "set" ? { value: op.value } : {}),
          expectedRevision: parseExpectedRevision(op.expectedRevision) ?? 0,
        };
      });
      return callHttp("PATCH", "/api/v1/views/kv", ctx, { body: { scope, ops } });
    }
    if (typeof data.key !== "string" || !data.key) throw new Error(pt("InvalidKVKeyError"));
    if (kind === "kv.set") {
      if (typeof data.value !== "string") throw new Error(pt("InvalidKVValueError"));
      const expectedRevision = parseExpectedRevision(data.expectedRevision);
      return callHttp("PUT", "/api/v1/views/kv", ctx, {
        body: expectedRevision !== undefined
          ? { scope, key: data.key, value: data.value, expectedRevision }
          : { scope, key: data.key, value: data.value },
      });
    }
    const expectedRevision = parseExpectedRevision(data.expectedRevision);
    await callHttp("DELETE", "/api/v1/views/kv", ctx, { params: { query: expectedRevision !== undefined ? { scope, key: data.key, expectedRevision } : { scope, key: data.key } } });
    return {};
  }

  if (kind === "table.getSchema") {
    return callHttp("GET", "/api/v1/workspace/tables/{id}", ctx, { params: { path: { id: assertTableScope(data, ctx, false) } } });
  }

  if (kind === "table.queryWindow" || kind === "table.queryStats") {
    const id = assertTableScope(data, ctx, false);
    if (data.query !== undefined && !isPlainObject(data.query)) throw new Error("Query must be a plain object.");
    const url = kind === "table.queryWindow" ? "/api/v1/workspace/tables/{id}/rows/window" : "/api/v1/workspace/tables/{id}/rows/query";
    return callHttp("POST", url, ctx, { params: { path: { id } }, body: (data.query ?? {}) as Schemas["http.TableWindowReq"] });
  }

  if (kind === "table.mutateRows") {
    const id = assertTableScope(data, ctx, true);
    if (!isPlainObject(data.payload)) throw new Error("Mutation payload must be a plain object.");
    const body = { ...data.payload };
    const op = typeof body.op === "string" ? body.op : undefined;
    delete body.op;
    if (op === "insert" || (!op && Array.isArray(body.rows))) return callHttp("POST", "/api/v1/workspace/tables/{id}/rows", ctx, { params: { path: { id } }, body });
    if (op === "delete" || (!op && (Array.isArray(body.rowIDs) || body.filter !== undefined))) {
      if (target.kind === "plugin") {
        await confirmPluginBulkDelete(target.name, id, body, ctx.signal);
      }
      return callHttp("POST", "/api/v1/workspace/tables/{id}/rows/delete", ctx, { params: { path: { id } }, body });
    }
    return callHttp("PATCH", "/api/v1/workspace/tables/{id}/rows", ctx, { params: { path: { id } }, body });
  }

  if (kind === "request") {
    const method = (typeof data.method === "string" ? data.method.toUpperCase() : "GET") as HttpMethod;
    if (!["GET", "POST", "PUT", "PATCH", "DELETE"].includes(method)) {
      throw new Error(pt("UnsupportedOpError"));
    }
    const normalizedPath = normalizeRequestPath(data.path);
    if (target.kind === "plugin" && method === "POST") {
      const sendMatch = /^\/api\/v1\/channels\/([^/]+)\/messages\/?$/.exec(normalizedPath);
      if (sendMatch) {
        await confirmPluginSendMessage(target.name, decodeURIComponent(sendMatch[1]), data.body, ctx.signal);
      }
      const bulkDelMatch = /^\/api\/v1\/workspace\/tables\/([^/]+)\/rows\/delete\/?$/.exec(normalizedPath);
      if (bulkDelMatch) {
        await confirmPluginBulkDelete(target.name, decodeURIComponent(bulkDelMatch[1]), data.body, ctx.signal);
      }
    }
    const query = serializeQueryParams(data.query);
    return callHttp(method, normalizedPath, ctx, { ...(query ? { params: { query } } : {}), ...(data.body !== undefined ? { body: data.body } : {}) });
  }

  throw new Error(pt("UnsupportedOpError"));
};

export const abortOp: BridgeOpHandler = (data, ctx) => {
  if (typeof data.requestID === "string" && data.requestID) ctx.abortRequest(data.requestID);
  return {};
};
