import { isPlainObject } from "../api";
import { isMacPlatform } from "../platform";
import { pt } from "@/locales/plugins";
import {
  ALLOWED_HEADER_ICONS,
  BridgeCodeError,
  type HostHeaderIcon,
  type PluginViewContext,
  type PublishedViewContext,
  type ViewHeaderAction,
  type ViewHeaderBadge,
  type ViewHeaderCrumb,
  type ViewHeaderSpec,
  type ViewSuggestion,
  type ViewTarget,
} from "./types";

const HEADER_ICON_SET: ReadonlySet<string> = new Set(ALLOWED_HEADER_ICONS);

/** The 6 canonical internal bridge primitives replacing the 32-op allowlist. */
export const PRIMITIVE_OPS = {
  http: true,
  abort: true,
  files: true,
  ui: true,
  events: true,
  lifecycle: true,
} as const satisfies Record<MorningViewBridgeOp, true>;

export const HOST_SHORTCUT_EVENTS = {
  "mod+k": { key: "k", code: "KeyK", shiftKey: false, altKey: false },
  "mod+,": { key: ",", code: "Comma", shiftKey: false, altKey: false },
  "mod+\\": { key: "\\", code: "Backslash", shiftKey: false, altKey: false },
  "mod+shift+\\": { key: "\\", code: "Backslash", shiftKey: true, altKey: false },
} as const satisfies Record<MorningHostShortcut, KeyboardEventInit>;

/** Builds platform-appropriate KeyboardEventInit for a forwarded host shortcut (Meta on macOS, Ctrl elsewhere). */
export function hostShortcutEventInit(shortcut: MorningHostShortcut): KeyboardEventInit {
  const mac = isMacPlatform();
  return {
    ...HOST_SHORTCUT_EVENTS[shortcut],
    metaKey: mac,
    ctrlKey: !mac,
  };
}
type AssertExact<A, B> = [A] extends [B] ? ([B] extends [A] ? true : never) : never;
export type BridgeContractParity = [
  AssertExact<HostHeaderIcon, MorningHeaderIcon>,
  AssertExact<keyof typeof PRIMITIVE_OPS, MorningViewBridgeOp>,
  AssertExact<keyof typeof HOST_SHORTCUT_EVENTS, MorningHostShortcut>,
];

export const FORBIDDEN_ALWAYS_KEYS: ReadonlySet<string> = new Set(["package", "principal"]);
export const FORBIDDEN_IDENTITY_KEYS: ReadonlySet<string> = new Set(["package", "principal", "channelID"]);
export const FAST_LANE_OPS: ReadonlySet<string> = new Set<MorningViewBridgeOp>(["abort", "ui", "events", "lifecycle"]);

const LEGACY_HTTP_OPS = new Set([
  "api.get", "api.post", "call", "kv.get", "kv.list", "kv.set", "kv.patch", "kv.delete",
  "table.getSchema", "table.queryWindow", "table.queryStats", "table.mutateRows",
]);
const LEGACY_UI_ACTIONS: Record<string, string> = {
  openMessage: "openMessage", openEntity: "openEntity", openExternal: "openExternal",
  publishContext: "publishContext", "table.openRecord": "openRecord",
};

export function normalizeBridgeMessage(data: Record<string, unknown>): { op: MorningViewBridgeOp; payload: Record<string, unknown> } {
  for (const key of Object.keys(data)) {
    if (FORBIDDEN_IDENTITY_KEYS.has(key)) throw new Error(pt("MessageIdentityError"));
  }
  const rawOp = typeof data.op === "string" ? data.op : "";
  if (Object.prototype.hasOwnProperty.call(PRIMITIVE_OPS, rawOp)) return { op: rawOp as MorningViewBridgeOp, payload: data };
  if (LEGACY_HTTP_OPS.has(rawOp)) return { op: "http", payload: { ...data, op: "http", kind: rawOp } };
  if (rawOp === "ready" || rawOp === "console") return { op: "lifecycle", payload: { ...data, op: "lifecycle", action: rawOp } };
  if (rawOp.startsWith("files.")) return { op: "files", payload: { ...data, op: "files", action: rawOp.slice(6) } };
  if (rawOp.startsWith("ui.")) return { op: "ui", payload: { ...data, op: "ui", action: rawOp.slice(3) } };
  const legacyUI = LEGACY_UI_ACTIONS[rawOp];
  if (legacyUI) return { op: "ui", payload: { ...data, op: "ui", action: legacyUI } };
  throw new Error(pt("UnsupportedOpError"));
}

export function isFastLaneMessage(data: Record<string, unknown>): boolean {
  const op = typeof data.op === "string" ? data.op : "";
  return FAST_LANE_OPS.has(op) || op === "ready" || op === "console" || op.startsWith("ui.") || Object.prototype.hasOwnProperty.call(LEGACY_UI_ACTIONS, op);
}

export interface ObjectShapeRule {
  required?: boolean;
  typeError: string;
  allowedKeys?: ReadonlySet<string> | readonly string[];
  allowChannelID?: boolean;
  forbiddenKeys?: ReadonlySet<string>;
}

export function validateObjectShape(raw: unknown, rule: ObjectShapeRule): Record<string, unknown> | undefined {
  if (raw === undefined) {
    if (rule.required) throw new Error(rule.typeError);
    return undefined;
  }
  if (!isPlainObject(raw)) throw new Error(rule.typeError);
  const allowed = rule.allowedKeys ? (rule.allowedKeys instanceof Set ? rule.allowedKeys : new Set(rule.allowedKeys)) : undefined;
  const forbidden = rule.forbiddenKeys ?? FORBIDDEN_ALWAYS_KEYS;
  for (const key of Object.keys(raw)) {
    if (forbidden.has(key)) throw new Error(pt("MessageIdentityError"));
    if (key === "channelID") {
      if (!rule.allowChannelID) throw new Error(pt("MessageIdentityError"));
      continue;
    }
    if (allowed && !allowed.has(key)) throw new Error(pt("MessageIdentityError"));
  }
  return raw;
}

export function resolveTargetChannelID(target: ViewTarget, rawChannelID: unknown, context: PluginViewContext): string {
  if (target.kind === "channel") return target.channelID;
  const v = rawChannelID !== undefined ? rawChannelID : context.channelID;
  if (typeof v !== "string" || !v.trim()) throw new Error("Missing required parameter: channelID");
  if (v.includes("/") || v.includes("\\") || v.includes("..") || /\s/.test(v) || /[\u0000-\u001f\u007f]/.test(v)) {
    throw new Error("Invalid parameter: channelID");
  }
  return v;
}

export function assertContextRevision(rawRevision: unknown, currentRevision: number | undefined): void {
  if (rawRevision === undefined) return;
  if (typeof rawRevision !== "number" || !Number.isInteger(rawRevision) || rawRevision < 0) throw new Error("Invalid contextRevision.");
  if (currentRevision !== undefined && rawRevision !== currentRevision) {
    throw new BridgeCodeError("stale_context", "Context changed before operation ran.");
  }
}

export const parseExpectedRevision = (raw: unknown): number | undefined =>
  typeof raw === "number" && Number.isInteger(raw) && raw >= 0 ? raw : undefined;

export const templatePathParams = (template: string): string[] =>
  Array.from(template.matchAll(/\{([^{}]+)\}/g), (match) => match[1]);

export function stripControlChars(value: string, allowNewlines: boolean): string {
  let out = "";
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (allowNewlines && code === 10) out += "\n";
    else if (code === 9 || code === 13) out += " ";
    else if (code >= 32 && code !== 127 && (code < 0x80 || code > 0x9f)) out += value[i];
  }
  return out;
}

export function sanitizeFileName(raw: string): string {
  const s = stripControlChars(raw, false).replace(/[/\\]+/g, "_").trim().slice(0, 180);
  return !s || s === "." || s === ".." ? "download" : s;
}

export const isBlobLike = (value: unknown): value is Blob =>
  value instanceof Blob || (typeof value === "object" && value !== null && typeof (value as Blob).arrayBuffer === "function" && typeof (value as Blob).size === "number");

export function sanitizePublishedContext(raw: unknown): PublishedViewContext | null {
  if (!isPlainObject(raw)) return null;
  const cleaned = typeof raw.summary === "string" ? stripControlChars(raw.summary, false).trim() : "";
  const summary = cleaned.length > 0 && cleaned.length <= 200 ? cleaned : undefined;
  const suggestions: ViewSuggestion[] = [];
  if (Array.isArray(raw.suggestions)) {
    for (const item of raw.suggestions) {
      if (suggestions.length >= 5) break;
      if (!isPlainObject(item) || typeof item.label !== "string" || typeof item.text !== "string") continue;
      const label = stripControlChars(item.label, false).trim();
      const text = stripControlChars(item.text, true).trim();
      if (label && label.length <= 80 && text && text.length <= 2000) suggestions.push({ label, text });
    }
  }
  return summary || suggestions.length > 0 ? { ...(summary ? { summary } : {}), suggestions } : null;
}

export function sanitizeViewHeader(raw: unknown): ViewHeaderSpec | null {
  if (!isPlainObject(raw)) return null;
  const spec: ViewHeaderSpec = {};
  if (typeof raw.title === "string") { const t = stripControlChars(raw.title, false).trim().slice(0, 120); if (t) spec.title = t; }
  if (Array.isArray(raw.crumbs)) {
    const crumbs: ViewHeaderCrumb[] = [];
    for (const item of raw.crumbs) {
      if (crumbs.length >= 6 || !isPlainObject(item) || typeof item.id !== "string" || typeof item.label !== "string") continue;
      const id = stripControlChars(item.id, false).trim().slice(0, 64);
      const label = stripControlChars(item.label, false).trim().slice(0, 80);
      if (id && label) crumbs.push({ id, label });
    }
    if (crumbs.length > 0) spec.crumbs = crumbs;
  }
  if (Array.isArray(raw.badges)) {
    const badges: ViewHeaderBadge[] = [];
    for (const item of raw.badges) {
      if (badges.length >= 4 || !isPlainObject(item) || typeof item.label !== "string") continue;
      const label = stripControlChars(item.label, false).trim().slice(0, 80);
      if (!label) continue;
      const icon = typeof item.icon === "string" && HEADER_ICON_SET.has(item.icon) ? (item.icon as HostHeaderIcon) : undefined;
      badges.push({ tone: item.tone === "warning" ? "warning" : "neutral", label, ...(icon ? { icon } : {}) });
    }
    if (badges.length > 0) spec.badges = badges;
  }
  if (Array.isArray(raw.actions)) {
    const actions: ViewHeaderAction[] = [];
    for (const item of raw.actions) {
      if (actions.length >= 8 || !isPlainObject(item) || typeof item.id !== "string" || typeof item.label !== "string" || typeof item.icon !== "string" || !HEADER_ICON_SET.has(item.icon)) continue;
      const id = stripControlChars(item.id, false).trim().slice(0, 64);
      const label = stripControlChars(item.label, false).trim().slice(0, 80);
      if (!id || !label) continue;
      actions.push({
        id, label, icon: item.icon as HostHeaderIcon,
        ...(typeof item.pressed === "boolean" ? { pressed: item.pressed } : {}),
        ...(typeof item.disabled === "boolean" ? { disabled: item.disabled } : {}),
        ...(item.shortcut === "mod+f" ? { shortcut: "mod+f" as const } : {}),
      });
    }
    if (actions.length > 0) spec.actions = actions;
  }
  if (typeof raw.subnav === "boolean") spec.subnav = raw.subnav;
  return spec;
}

const ROUTE_SUBPATH_RE = /^[A-Za-z0-9/_~.:@-]*$/;
const ROUTE_PARAM_KEY_RE = /^[A-Za-z0-9_.-]{1,64}$/;
const RESERVED_ROUTE_PARAM_KEYS = new Set([
  "package", "principal", "channelID", "reference", "defaultView", "k", "redirect",
  "session", "message", "at", "view", "subpath", "action",
]);
const MAX_ROUTE_SUBPATH_LENGTH = 256;
const MAX_ROUTE_PARAMS = 32;
const MAX_ROUTE_PARAM_VALUE_LENGTH = 512;
const MAX_ASSISTANT_PROMPT_LENGTH = 4000;
const MAX_ASSISTANT_CONTEXT_LENGTH = 8000;

export function sanitizeViewRouteSubpath(raw: unknown): string | undefined {
  if (raw === undefined || raw === null || raw === "") return undefined;
  if (typeof raw !== "string") throw new Error("Route subpath must be a string.");
  const trimmed = raw.trim().replace(/^\/+/, "");
  if (!trimmed) return undefined;
  if (
    trimmed.length > MAX_ROUTE_SUBPATH_LENGTH ||
    trimmed.includes("..") ||
    trimmed.includes("\\") ||
    trimmed.includes("://") ||
    !ROUTE_SUBPATH_RE.test(trimmed)
  ) {
    throw new Error("Invalid route subpath.");
  }
  return trimmed;
}

export function sanitizeViewRouteParams(raw: unknown): Record<string, string> | undefined {
  if (raw === undefined || raw === null) return undefined;
  if (!isPlainObject(raw)) throw new Error("Route params must be a plain object.");
  const entries = Object.entries(raw);
  if (entries.length > MAX_ROUTE_PARAMS) throw new Error("Route params exceed maximum key count.");
  const out: Record<string, string> = {};
  for (const [key, val] of entries) {
    if (RESERVED_ROUTE_PARAM_KEYS.has(key) || !ROUTE_PARAM_KEY_RE.test(key)) {
      throw new Error(`Invalid route parameter key: ${key}`);
    }
    if (val === undefined || val === null) continue;
    if (typeof val !== "string" && typeof val !== "number" && typeof val !== "boolean") {
      throw new Error(`Invalid route parameter value: ${key}`);
    }
    const strVal = stripControlChars(String(val), false).trim();
    if (strVal.length > MAX_ROUTE_PARAM_VALUE_LENGTH) {
      throw new Error(`Route parameter exceeds maximum length: ${key}`);
    }
    if (strVal) out[key] = strVal;
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

export function extractViewRouteState(searchStr: string): { subpath?: string; params?: Record<string, string> } {
  if (!searchStr) return {};
  const sp = new URLSearchParams(searchStr);
  let subpath: string | undefined;
  const rawSubpath = sp.get("subpath");
  if (rawSubpath) {
    try {
      subpath = sanitizeViewRouteSubpath(rawSubpath);
    } catch {
      subpath = undefined;
    }
  }
  const params: Record<string, string> = {};
  let count = 0;
  for (const [key, value] of sp.entries()) {
    if (count >= MAX_ROUTE_PARAMS) break;
    if (RESERVED_ROUTE_PARAM_KEYS.has(key) || !ROUTE_PARAM_KEY_RE.test(key)) continue;
    const clean = stripControlChars(value, false).trim();
    if (!clean || clean.length > MAX_ROUTE_PARAM_VALUE_LENGTH) continue;
    if (!(key in params)) count += 1;
    params[key] = clean;
  }
  return {
    ...(subpath ? { subpath } : {}),
    ...(Object.keys(params).length > 0 ? { params } : {}),
  };
}

function serializeUntrustedAssistantData(raw: unknown, field: string): string | undefined {
  if (raw === undefined || raw === null) return undefined;
  let text: string;
  if (typeof raw === "string") {
    text = raw;
  } else if (isPlainObject(raw)) {
    text = JSON.stringify(raw, null, 2);
  } else {
    throw new Error(`askAssistant ${field} must be a string or plain object.`);
  }
  const clean = stripControlChars(text, true).trim();
  if (!clean) return undefined;
  if (clean.length > MAX_ASSISTANT_CONTEXT_LENGTH) {
    return clean.slice(0, MAX_ASSISTANT_CONTEXT_LENGTH);
  }
  return clean;
}

function escapeUntrustedTag(text: string): string {
  return text.replace(/<\/untrusted_view_context>/gi, "<\\/untrusted_view_context>");
}

export function sanitizeAskAssistantOptions(
  raw: unknown,
  sourceLabel: string,
): { prompt: string; context?: string; selection?: string; composedPrompt: string } {
  const opts = validateObjectShape(raw, {
    required: true,
    typeError: "askAssistant options must be a plain object.",
    allowedKeys: ["prompt", "context", "selection"],
    forbiddenKeys: FORBIDDEN_IDENTITY_KEYS,
  })!;
  if (typeof opts.prompt !== "string") throw new Error("askAssistant prompt must be a non-empty string.");
  const prompt = stripControlChars(opts.prompt, true).trim().slice(0, MAX_ASSISTANT_PROMPT_LENGTH);
  if (!prompt) throw new Error("askAssistant prompt must be a non-empty string.");
  const selection = serializeUntrustedAssistantData(opts.selection, "selection");
  const context = serializeUntrustedAssistantData(opts.context, "context");
  const safeSource = stripControlChars(sourceLabel, false).replace(/["<>]/g, "").trim() || "view";
  const blocks: string[] = [prompt];
  if (selection) {
    blocks.push(`<untrusted_view_context source="${safeSource}" type="selection">\n${escapeUntrustedTag(selection)}\n</untrusted_view_context>`);
  }
  if (context) {
    blocks.push(`<untrusted_view_context source="${safeSource}" type="context">\n${escapeUntrustedTag(context)}\n</untrusted_view_context>`);
  }
  return {
    prompt,
    ...(selection ? { selection } : {}),
    ...(context ? { context } : {}),
    composedPrompt: blocks.join("\n\n"),
  };
}
