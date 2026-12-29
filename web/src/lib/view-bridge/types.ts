import type { Schemas } from "../api";
import type { UploadSource } from "../file-upload";

export { errorFrom as extractApiError } from "../api";

export type CallResult = Schemas["http.CallFunctionResp"];
export type ChannelUIAsset = Schemas["http.ChannelUIAssetResp"];

export const ALLOWED_HEADER_ICONS = [
  "search", "info", "refresh", "users", "calendar", "filter",
  "plus", "download", "cloud-off", "database", "settings", "panel-right",
] as const satisfies readonly MorningHeaderIcon[];

export type HostHeaderIcon = (typeof ALLOWED_HEADER_ICONS)[number];
export type ViewHeaderCrumb = MorningViewHeaderCrumb;
export type ViewHeaderBadge = MorningViewHeaderBadge;
export type ViewHeaderAction = MorningViewHeaderAction;
export type ViewHeaderSpec = MorningViewHeaderSpec;
export type ViewHeaderActionEvent = MorningViewActionEvent;
export type MorningContextAction = NonNullable<MorningViewContext["actions"]>[number];
export type ViewUploadFileResult = MorningViewUploadFileResult;
export type ViewUploadInfo = MorningViewUploadInfo;
export type ViewUploadOrigin = MorningViewUploadOrigin;
export type ViewUploadPoint = { x: number; y: number };
export type ViewUploadFrame = MorningViewUploadFrame;
export type PluginViewSlot = MorningViewSlot;
export type PluginViewLayout = MorningViewLayout;
export type PluginViewSubnav = MorningViewSubnav;
export type PluginViewEntitySource = MorningEntityDetailSource;
export type PluginViewContext = MorningViewContext & {
  pluginConfig?: Record<string, unknown>;
  pluginTemplates?: Record<string, string>;
  pluginPermissions?: readonly string[];
};
export type ViewSuggestion = MorningViewSuggestion;
export type ViewColorScheme = NonNullable<MorningTheme["colorScheme"]>;

export interface InvokePluginActionRequest {
  actionID: string;
  package: string;
  channelID: string;
  sessionID?: string;
  messageID?: string;
}

export const isInlineAutoHeightSlot = (slot: PluginViewSlot): boolean =>
  slot === "entity.detail" || slot === "dashboard.widget" || slot === "record.detail";

export const isDatabasePluginSlot = (slot: PluginViewSlot): boolean =>
  slot === "table.view" || slot === "dashboard.widget" || slot === "record.detail";

export type ViewPoolZone = "main" | "aside" | "inline";
export type ViewRouteHost =
  | { kind: "channel"; channelID: string }
  | { kind: "entities" }
  | { kind: "workspace" }
  | { kind: "plugin" };

/** Normalizes inline panel heights to a non-negative integer without an artificial 2400px ceiling. */
export const normalizeInlinePanelHeight = (px: number): number =>
  Number.isFinite(px) ? Math.max(0, Math.ceil(px)) : 0;

export const clampInlinePanelHeight = normalizeInlinePanelHeight;

export type ViewRuntimeStatus = "loading" | "ready" | "error";

export type ViewFrameCapability = "media" | "pointerLock" | "fullscreen" | "clipboard";

export type ViewTarget =
  | { kind: "plugin"; name: string; entryID: string; sha: string; reference?: string }
  | {
      kind: "channel";
      channelID: string;
      sha: string;
      entrySHA256?: string;
      assets?: Record<string, ChannelUIAsset>;
      documentRef?: string;
      header?: "view";
      capabilities?: readonly ViewFrameCapability[];
    };

export interface AskAssistantRequest {
  prompt: string;
  context?: string;
  selection?: string;
  composedPrompt: string;
}

export interface PublishedViewContext { summary?: string; suggestions: ViewSuggestion[] }

export interface UseStatelessViewOptions {
  context?: PluginViewContext;
  visible?: boolean;
  zone?: ViewPoolZone;
  routeHost?: ViewRouteHost;
  handshakeTimeoutMs?: number;
  watchRenewIntervalMs?: number;
  allowSuggestions?: boolean;
  hostLabel?: string;
  viewerKey?: string;
  ownPageIDs?: readonly string[];
  allowedTableIDs?: readonly string[];
  allowTableWrite?: boolean;
  onOpenRecord?: (rowID: string, tableID: string) => void;
  onInsertDraft?: (text: string, opts?: { channelID?: string; sessionID?: string }) => boolean | void | Promise<boolean | void>;
  onInvokeAction?: (invocation: InvokePluginActionRequest) => void | Promise<void>;
  onAskAssistant?: (request: AskAssistantRequest) => void | Promise<void>;
  onHeightChange?: (height: number) => void;
  onHeaderChange?: (header: ViewHeaderSpec | null) => void;
  onSubnavOpenChange?: (open: boolean) => void;
}

export interface LoadedViewInstance {
  targetKey: string;
  target: ViewTarget;
  sha: string;
  reloadCount: number;
  scheme: ViewColorScheme;
  inlineKit?: boolean;
}

export interface ReplyErrorMeta { status?: number; code?: string; data?: unknown; current?: unknown }

export interface TransferableEnvelopeResult {
  readonly __transfer: "json-envelope";
  readonly buffer: ArrayBuffer;
  readonly wrapData?: boolean;
  readonly source?: "backup";
  readonly unwrapOutput?: boolean;
}

export const isArrayBufferLike = (value: unknown): value is ArrayBuffer =>
  value instanceof ArrayBuffer || Object.prototype.toString.call(value) === "[object ArrayBuffer]";

export const isTransferableEnvelope = (value: unknown): value is TransferableEnvelopeResult =>
  typeof value === "object" &&
  value !== null &&
  (value as Partial<TransferableEnvelopeResult>).__transfer === "json-envelope" &&
  isArrayBufferLike((value as Partial<TransferableEnvelopeResult>).buffer);

export interface ActiveUploadRecord {
  controller: AbortController;
  info: ViewUploadInfo;
  origin: ViewUploadOrigin;
  point?: ViewUploadPoint;
}

export interface RouterLocationSnapshot { searchStr?: string; search?: Record<string, unknown> }
export type ViewErrorKey = "HandshakeTimeoutDescription" | "NavigationClosedError" | "ViewCrashedTitle" | "";

export type NavigateFn = (options: {
  to: string;
  params?: Record<string, string | undefined>;
  search?: Record<string, unknown>;
  replace?: boolean;
}) => unknown;

export interface ViewBridgeLiveState {
  readonly context: PluginViewContext;
  readonly visible: boolean;
  readonly zone: ViewPoolZone;
  readonly allowSuggestions: boolean;
  readonly options?: UseStatelessViewOptions;
}

export interface BridgeOpContext {
  readonly owner: object;
  readonly instance: LoadedViewInstance;
  readonly signal?: AbortSignal;
  viewHeaders(): Record<string, string>;
  readonly live: () => ViewBridgeLiveState;
  getLocation(): RouterLocationSnapshot | undefined;
  navigate: NavigateFn;
  openEvidence?: (uri: string) => boolean | void;
  takeHostUserActivation(): boolean;
  startUpload(source: UploadSource, origin: ViewUploadOrigin, headers?: Record<string, string>): ViewUploadInfo;
  cancelUpload(uploadID: string): void;
  abortRequest(requestID: string): void;
  setHeader(header: ViewHeaderSpec): void;
  setSubnavOpen(open: boolean): void;
  setHeight(height: number): void;
  setPublishedContext(ctx: PublishedViewContext | null): void;
  markReady(): {
    type: "morning-plugin";
    event: "theme";
    value: Record<string, string>;
    context: PluginViewContext;
    capabilities: MorningViewCapability[];
  };
  appendConsoleLog(text: string): void;
  failStartup(message: string): void;
}

export type BridgeOpHandler = (data: Record<string, unknown>, ctx: BridgeOpContext) => Promise<unknown> | unknown;

export const TRANSFER_THRESHOLD_BYTES = 32 * 1024;
export const DEFAULT_HANDSHAKE_TIMEOUT_MS = 10_000;
export const DEFAULT_IDLE_TIMEOUT_MS = 10 * 60_000;
export const MAX_POOLED_MAIN_VIEWS = 3;
export const MAX_POOLED_ASIDE_VIEWS = 2;
export const MAX_POOLED_PLUGIN_VIEWS = MAX_POOLED_MAIN_VIEWS + MAX_POOLED_ASIDE_VIEWS;
export const DRAFT_INSERT_ACK_TIMEOUT_MS = 1_500;
export const MAX_BRIDGE_CONCURRENT = 16;
export const MAX_SEEN_IDS = 512;
export const MAX_QUEUED_OPS = 512;
export const HEADER_SETTLE_TIMEOUT_MS = 800;
export const MAX_TOAST_MESSAGE_LENGTH = 240;
export const MAX_COPY_TEXT_LENGTH = 1024 * 1024;

export class BridgeCodeError extends Error {
  readonly code: string;
  readonly status?: number;
  constructor(code: string, message: string, status?: number) {
    super(message);
    this.code = code;
    this.status = status;
  }
}

const IGNORED_CONSOLE_ERRORS = [
  /^ResizeObserver loop completed with undelivered notifications\.?$/i,
  /^ResizeObserver loop limit exceeded\.?$/i,
];
const EXT_LOC = /^(?:chrome-extension|moz-extension|safari-web-extension|safari-extension|edge-extension):\/\/[^/\s:]+(?:\/\S*)?:\d+(?::\d+)?$/i;
const V8_HEADER = /^(?:[A-Za-z_$][A-Za-z0-9_$.]*:(?:\s.*)?|[A-Za-z_$][A-Za-z0-9_$.]*(?:Error|Exception))$/;
const V8_PAREN = /^at\s+.+\(([^()]+)\)$/;
const V8_BARE = /^at\s+(?:async\s+)?(\S+)$/;
const BARE_URL = /^(?:[a-z][a-z0-9+.-]*:\/\/|blob:)\S+:\d+(?::\d+)?$/i;
const AT_FRAME = /^(?:(?:(?:async|bound|get|set)\s+)?[^\s@]+|(?:global|module|eval)\s+code)?@(\S+|\[native code\])$/i;
const LOOSE_AT = /^[^@]*@(\S+)$/;
const LOC_LINE = /:\d+(?::\d+)?$/;
const SCHEME_LOC = /^(?:[a-z][a-z0-9+.-]*:\/\/|blob:)/i;

function isExtensionOnlyStack(text: string): boolean {
  const trimmed = text.trim();
  if (!trimmed) return false;
  const lines = trimmed.split(/\r?\n/);
  let valid = true, hasHeader = false, sawV8 = false, sawOther = false, ext = 0, nonExt = 0;
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i].trim();
    if (!line) { valid = false; continue; }
    if (/^at\s+/.test(line)) {
      sawV8 = true;
      const p = V8_PAREN.exec(line);
      if (p) {
        const loc = p[1].trim();
        if (loc !== "<anonymous>" && loc !== "native") { if (EXT_LOC.test(loc)) ext += 1; else nonExt += 1; }
        continue;
      }
      const b = V8_BARE.exec(line);
      if (b && EXT_LOC.test(b[1])) ext += 1; else nonExt += 1;
      continue;
    }
    if (BARE_URL.test(line)) { sawOther = true; if (EXT_LOC.test(line)) ext += 1; else nonExt += 1; continue; }
    const at = AT_FRAME.exec(line);
    if (at) {
      const loc = at[1].trim();
      if (loc === "[native code]") { sawOther = true; continue; }
      if (LOC_LINE.test(loc) || SCHEME_LOC.test(loc)) { sawOther = true; if (EXT_LOC.test(loc)) ext += 1; else nonExt += 1; continue; }
    }
    if (i === 0 && lines.length > 1 && V8_HEADER.test(line)) { hasHeader = true; continue; }
    const loose = LOOSE_AT.exec(line);
    if (loose && (LOC_LINE.test(loose[1].trim()) || SCHEME_LOC.test(loose[1].trim())) && !EXT_LOC.test(loose[1].trim())) nonExt += 1;
    valid = false;
  }
  return valid && !(sawV8 && sawOther) && !(hasHeader && !sawV8) && ext > 0 && nonExt === 0;
}

export const isIgnoredPluginConsoleError = (text: string): boolean => {
  const normalized = String(text ?? "").trim();
  return IGNORED_CONSOLE_ERRORS.some((re) => re.test(normalized)) || isExtensionOnlyStack(normalized);
};

export const currentHostColorScheme = (): ViewColorScheme =>
  document.documentElement.classList.contains("dark") ? "dark" : "light";

export const requiresHeaderSettle = (target: ViewTarget | null): boolean =>
  target?.kind === "channel" && target.header === "view";

export function buildViewDocumentUrl(target: ViewTarget, sha = target.sha, scheme?: ViewColorScheme, inlineKit?: boolean): string {
  const params = new URLSearchParams();
  if (target.kind === "plugin" && target.reference) params.set("reference", target.reference);
  if (scheme) params.set("scheme", scheme);
  if (inlineKit) params.set("inlineKit", "1");
  const base = target.kind === "plugin"
    ? `/api/v1/views/plugin/${encodeURIComponent(target.name)}/${encodeURIComponent(target.entryID)}/${encodeURIComponent(sha)}`
    : `/api/v1/views/channel/${encodeURIComponent(target.channelID)}/${encodeURIComponent(sha)}`;
  const query = params.toString();
  return query ? `${base}?${query}` : base;
}

export const viewTargetKey = (target: ViewTarget | null): string =>
  !target ? "" : target.kind === "plugin" ? `plugin::${target.name}::${target.entryID}::${target.reference ?? ""}` : `channel::${target.channelID}`;

export const viewKVScope = (target: ViewTarget, viewerKey?: string, isAdmin?: boolean): string =>
  target.kind === "channel" ? `channel:${target.channelID}` : isAdmin === false && viewerKey ? `plugin:${target.name}:u:${viewerKey}` : `plugin:${target.name}:shared`;

export const viewIdentityHeaderValue = (target: ViewTarget): string =>
  target.kind === "channel" ? `channel:${target.channelID}` : `plugin:${target.name}`;

/** Builds host-owned X-Morning-View and X-Morning-View-Scope headers that subframes cannot override. */
export function buildViewRequestHeaders(target: ViewTarget, live?: ViewBridgeLiveState): Record<string, string> {
  const headers: Record<string, string> = { "X-Morning-View": viewIdentityHeaderValue(target) };
  if (!live) return headers;
  const parts: string[] = [];
  const { context, options } = live;
  if (isDatabasePluginSlot(context.slot) || (options?.allowedTableIDs && options.allowedTableIDs.length > 0)) {
    const allowed = options?.allowedTableIDs;
    const boundTable = context.tableID && (!allowed?.length || allowed.includes(context.tableID)) ? context.tableID : allowed?.[0];
    if (boundTable) parts.push(`table=${boundTable}`);
  }
  const readOnlySlot =
    context.slot === "dashboard.widget" || options?.allowTableWrite === false || context.canWrite === false || (isDatabasePluginSlot(context.slot) && context.isAdmin === false);
  if (readOnlySlot) parts.push("write=0");
  else if (isDatabasePluginSlot(context.slot) && options?.allowTableWrite === true) parts.push("write=1");
  if (parts.length > 0) headers["X-Morning-View-Scope"] = parts.join(";");
  return headers;
}

const PLUGIN_PERMISSION_IMPLIES: Readonly<Record<string, readonly string[]>> = {
  "library.write": ["library.read"],
  "channels.write": ["channels.read"],
  "people.write": ["people.read"],
  "events.write": ["events.read"],
};

export function hasPluginPermission(ctx: PluginViewContext, permission: string): boolean {
  if (!Array.isArray(ctx.pluginPermissions)) return false;
  if (ctx.pluginPermissions.includes(permission)) return true;
  return ctx.pluginPermissions.some((granted) => PLUGIN_PERMISSION_IMPLIES[granted]?.includes(permission));
}

export function collectPageAllowedTableIDs(
  ctx: PluginViewContext,
  allowedTableIDs?: readonly string[],
): string[] {
  const out = new Set<string>();
  if (Array.isArray(allowedTableIDs)) {
    for (const id of allowedTableIDs) {
      if (typeof id === "string" && id.trim()) out.add(id.trim());
    }
  }
  if (ctx.pluginTemplates && typeof ctx.pluginTemplates === "object") {
    for (const id of Object.values(ctx.pluginTemplates)) {
      if (typeof id === "string" && id.trim()) out.add(id.trim());
    }
  }
  if (ctx.pluginConfig && typeof ctx.pluginConfig === "object") {
    for (const val of Object.values(ctx.pluginConfig)) {
      if (val && typeof val === "object" && !Array.isArray(val)) {
        const tbl = (val as { table?: unknown }).table;
        if (typeof tbl === "string" && tbl.trim()) out.add(tbl.trim());
      }
    }
  }
  return Array.from(out);
}

export function computeViewCapabilities(
  target: ViewTarget, context: PluginViewContext, allowSuggestions: boolean,
  canInsertDraft = false, canInvokeAction = false, zone: ViewPoolZone = "main",
  allowedTableIDs?: readonly string[], allowTableWrite?: boolean, canAskAssistant = false,
): MorningViewCapability[] {
  const caps: MorningViewCapability[] = ["api.channel", "call", "events", "files.get", "files.save", "kv", "ui.copyText", "ui.setHeader", "ui.toast"];
  if (zone !== "inline" && !isInlineAutoHeightSlot(context.slot) && !isDatabasePluginSlot(context.slot)) caps.push("ui.setRoute", "ui.setSubnavOpen");
  if (target.kind === "plugin") caps.push("ui.openPage");
  if (target.kind === "plugin" || context.canWrite) caps.push("files.choose", "files.upload");
  if (context.slot === "channel.aside" || canInsertDraft) caps.push("ui.insertDraft");
  if (isInlineAutoHeightSlot(context.slot)) caps.push("ui.setHeight");
  if (context.isAdmin === true && (target.kind === "channel" || canInvokeAction)) caps.push("ui.invokeAction");
  if (context.isAdmin === true || canAskAssistant) caps.push("ui.askAssistant");
  if (allowSuggestions) caps.push("publishContext");
  if (target.kind === "plugin" && isDatabasePluginSlot(context.slot) && Array.isArray(allowedTableIDs) && allowedTableIDs.length > 0) {
    caps.push("table.read");
    if (context.isAdmin === true && allowTableWrite === true && context.slot !== "dashboard.widget") caps.push("table.write");
  } else if (target.kind === "plugin" && context.slot === "page") {
    const pageAllowed = collectPageAllowedTableIDs(context, allowedTableIDs);
    const hasLibRead = hasPluginPermission(context, "library.read");
    const hasLibWrite = hasPluginPermission(context, "library.write");
    if (hasLibRead || pageAllowed.length > 0) {
      caps.push("table.read");
      const canWriteTables = context.pluginPermissions !== undefined
        ? (hasLibWrite || Boolean(context.pluginTemplates && Object.keys(context.pluginTemplates).length > 0))
        : pageAllowed.length > 0;
      if (context.isAdmin === true && context.canWrite !== false && allowTableWrite !== false && canWriteTables) {
        caps.push("table.write");
      }
    }
  }
  return caps.sort();
}

export function normalizeContextSnapshot(target: ViewTarget | null, ctx: PluginViewContext): PluginViewContext {
  const snapshot: PluginViewContext = {
    ...ctx,
    ...(ctx.source ? { source: { ...ctx.source } } : {}),
    ...(ctx.layout ? { layout: { ...ctx.layout } } : {}),
    ...(ctx.subnav ? { subnav: { ...ctx.subnav } } : {}),
    ...(ctx.params ? { params: { ...ctx.params } } : {}),
    ...(ctx.widgetConfig ? { widgetConfig: { ...ctx.widgetConfig } } : {}),
    ...(ctx.allowedTableIDs ? { allowedTableIDs: [...ctx.allowedTableIDs] } : {}),
    ...(ctx.pluginConfig ? { pluginConfig: { ...ctx.pluginConfig } } : {}),
    ...(ctx.pluginTemplates ? { pluginTemplates: { ...ctx.pluginTemplates } } : {}),
    ...(ctx.pluginPermissions ? { pluginPermissions: [...ctx.pluginPermissions] } : {}),
  };
  if (target?.kind === "channel" || ctx.actions !== undefined) {
    snapshot.actions = ctx.isAdmin === true ? (ctx.actions ?? []).map((item) => ({ ...item })) : [];
  }
  return snapshot;
}

export const contextEqual = (a: PluginViewContext | null, b: PluginViewContext): boolean =>
  Boolean(a) && JSON.stringify(a) === JSON.stringify(b);

export const PLUGIN_THEME_TOKENS: ReadonlyArray<readonly [name: string, light: string, dark?: string]> = [
  ["background", "#ffffff", "#19191b"], ["foreground", "#1c1c21", "#ededf1"],
  ["muted-foreground", "#63636b", "#9c9ca6"], ["faint", "#85858d", "#85858f"],
  ["sidebar", "#f5f5f7", "#1e1e21"], ["sidebar-foreground", "#4b4b53", "#b9b9c1"],
  ["hover", "rgb(28 28 33 / 0.055)", "rgb(255 255 255 / 0.06)"], ["active", "rgb(28 28 33 / 0.095)", "rgb(255 255 255 / 0.11)"],
  ["sidebar-active-bg", "#ffffff", "rgb(255 255 255 / 0.10)"],
  ["sidebar-active-shadow", "0 1px 2px rgb(0 0 0 / 0.08), 0 0 0 0.5px rgb(0 0 0 / 0.07)", "inset 0 0.5px 0 rgb(255 255 255 / 0.08), 0 1px 2px rgb(0 0 0 / 0.25)"],
  ["mark", "#1c1c21", "#ededf1"], ["muted", "#f1f1f4", "#27272b"],
  ["card", "#ffffff", "#202024"], ["card-foreground", "#1c1c21", "#ededf1"],
  ["popover", "#ffffff", "#242428"], ["popover-foreground", "#1c1c21", "#ededf1"],
  ["accent", "rgb(28 28 33 / 0.055)", "rgb(255 255 255 / 0.06)"], ["accent-foreground", "#1c1c21", "#ededf1"],
  ["primary", "#1c1c21", "#ededf1"], ["primary-foreground", "#ffffff", "#18181b"], ["primary-soft", "#ededf1", "#2c2c32"],
  ["secondary", "#f1f1f4", "#27272b"], ["secondary-foreground", "#1c1c21", "#ededf1"], ["selected", "#ededf1", "#2c2c32"],
  ["cell-selected", "rgb(28 28 33 / 0.06)", "rgb(237 237 241 / 0.08)"], ["cell-range", "rgb(28 28 33 / 0.12)", "rgb(237 237 241 / 0.16)"],
  ["cell-range-line", "color-mix(in srgb, #1c1c21 12%, #ececef)", "color-mix(in srgb, #ededf1 16%, #2c2c31)"],
  ["destructive", "#d13b3b", "#f28b82"], ["destructive-foreground", "#ffffff", "#0d1626"], ["destructive-soft", "#fbe9e7", "#3a1d1b"],
  ["success", "#189a58", "#6fd99b"], ["success-soft", "#e2f1e7", "#16301f"],
  ["warning", "#b45309", "#f2b544"], ["warning-soft", "#fbf0dc", "#33280f"],
  ["highlight", "#fdf0c4", "#3a3016"],
  ["money-soft", "#fdeee1", "#38251a"], ["money-foreground", "#8a3b0e", "#f2bd93"],
  ["media-overlay", "rgb(12 12 14 / 0.62)", "rgb(12 12 14 / 0.62)"], ["media-overlay-foreground", "#ffffff", "#ffffff"],
  ["running", "#2f6bd6", "#8fb7f5"],
  ["event-message", "#2f7bff", "#6fa8ff"],
  ["event-people", "#0c9a62", "#4fd6a0"],
  ["event-channel", "#0891b2", "#4cc9e0"],
  ["event-run", "#6b5cf0", "#a79eff"],
  ["event-outbox", "#c97800", "#f7b84b"],
  ["event-bot", "#a24be0", "#d09bff"],
  ["event-custom", "#e8456f", "#ff8aa8"],
  ["border", "#e5e5ea", "#2e2e34"], ["border-subtle", "#ededf1", "#26262b"],
  ["seg-track", "#eaeaef", "rgb(255 255 255 / 0.045)"], ["grid-line", "#ececef", "#2c2c31"],
  ["document-inline-code", "#c2413a", "#f0857c"], ["document-code-keyword", "#a142c4", "#d29af0"],
  ["document-code-type", "#2f6bd6", "#8fb7f5"], ["document-code-string", "#2f7d4f", "#8fd3a7"],
  ["input", "#d8d8de", "#3a3a40"], ["ring", "#707079", "#a1a1aa"], ["scrim", "rgb(15 15 15 / 0.32)", "rgb(0 0 0 / 0.5)"],
  ["option-0-bg", "#ececea", "#383836"], ["option-0-fg", "#3d3b37", "#e2e1dd"],
  ["option-1-bg", "#e4e3e0", "#43423f"], ["option-1-fg", "#48463f", "#d9d8d3"],
  ["option-2-bg", "#efe3dc", "#4a362c"], ["option-2-fg", "#5e3f2b", "#ecd3c4"],
  ["option-3-bg", "#fbe2cf", "#5b3a1f"], ["option-3-fg", "#7a3f12", "#f7cfae"],
  ["option-4-bg", "#f8ecc0", "#544619"], ["option-4-fg", "#5f4a0c", "#f1df9e"],
  ["option-5-bg", "#dcefe0", "#22432f"], ["option-5-fg", "#22543a", "#bfe5cb"],
  ["option-6-bg", "#dbe8f7", "#1f3b5c"], ["option-6-fg", "#1d4a7a", "#c0dbf6"],
  ["option-7-bg", "#ebe1f4", "#3d2d55"], ["option-7-fg", "#4d2f6e", "#dccaf3"],
  ["option-8-bg", "#f7e1ea", "#512a3e"], ["option-8-fg", "#6e2a49", "#f2c8da"],
  ["option-9-bg", "#fbe0dc", "#5a2a25"], ["option-9-fg", "#7d2a22", "#f6c6bf"],
  ["shadow-popover", "0 0 0 0.5px rgb(20 22 30 / 0.10), 0 2px 8px rgb(20 22 30 / 0.06), 0 16px 40px rgb(20 22 30 / 0.14)", "0 0 0 0.5px rgb(255 255 255 / 0.10), 0 2px 8px rgb(0 0 0 / 0.30), 0 16px 44px rgb(0 0 0 / 0.52)"],
  ["shadow-peek", "-1px 0 0 rgb(15 15 15 / 0.06), -12px 0 32px -8px rgb(15 15 15 / 0.12)", "-1px 0 0 rgb(255 255 255 / 0.06), -12px 0 32px -8px rgb(0 0 0 / 0.5)"],
  ["shadow-dialog", "0 0 0 0.5px rgb(20 22 30 / 0.10), 0 24px 64px -12px rgb(15 15 15 / 0.28)", "0 0 0 0.5px rgb(255 255 255 / 0.10), 0 24px 64px -12px rgb(0 0 0 / 0.6)"],
  ["shadow-xs", "0 1px 2px 0 rgb(15 15 15 / 0.05)", "0 1px 2px 0 rgb(0 0 0 / 0.3)"],
  ["shadow-sm", "0 1px 2px 0 rgb(15 15 15 / 0.05)", "0 1px 2px 0 rgb(0 0 0 / 0.3)"],
  ["shadow-md", "0 0 0 0.5px rgb(20 22 30 / 0.10), 0 2px 8px rgb(20 22 30 / 0.06), 0 16px 40px rgb(20 22 30 / 0.14)", "0 0 0 0.5px rgb(255 255 255 / 0.10), 0 2px 8px rgb(0 0 0 / 0.30), 0 16px 44px rgb(0 0 0 / 0.52)"],
  ["shadow-lg", "-1px 0 0 rgb(15 15 15 / 0.06), -12px 0 32px -8px rgb(15 15 15 / 0.12)", "-1px 0 0 rgb(255 255 255 / 0.06), -12px 0 32px -8px rgb(0 0 0 / 0.5)"],
  ["shadow-xl", "0 0 0 0.5px rgb(20 22 30 / 0.10), 0 24px 64px -12px rgb(15 15 15 / 0.28)", "0 0 0 0.5px rgb(255 255 255 / 0.10), 0 24px 64px -12px rgb(0 0 0 / 0.6)"],
  ["shadow-elevated", "0 0 0 0.5px rgb(20 22 30 / 0.10), 0 24px 64px -12px rgb(15 15 15 / 0.28)", "0 0 0 0.5px rgb(255 255 255 / 0.10), 0 24px 64px -12px rgb(0 0 0 / 0.6)"],
  ["text-doc", "16px"], ["text-title", "32px"],
  ["grid-row-hover", "color-mix(in oklab, rgb(28 28 33 / 0.055) 60%, transparent)", "color-mix(in oklab, rgb(255 255 255 / 0.06) 60%, transparent)"],
  ["spacing", "4px"], ["sidebar-width", "200px"], ["sidebar-width-medium", "192px"],
  ["subnav-width", "260px"], ["subnav-width-wide", "260px"], ["topbar-height", "44px"],
  ["doc-width", "896px"], ["tree-row", "28px"], ["peek-width", "600px"],
  ["radius-chip", "4px"], ["radius-control", "6px"], ["radius-card", "8px"],
  ["radius-dialog", "12px"], ["radius-composer", "12px"], ["radius-pill", "999px"],
  ["duration-base", "160ms"], ["ease-out", "cubic-bezier(0.2, 0.8, 0.2, 1)"],
];

export function collectPluginTheme(): Record<string, string> {
  const style = getComputedStyle(document.documentElement);
  const dark = document.documentElement.classList.contains("dark");
  const tokens: Record<string, string> = { colorScheme: dark ? "dark" : "light" };
  for (const [name, lightFallback, darkFallback] of PLUGIN_THEME_TOKENS) {
    const val = style.getPropertyValue(`--${name}`).trim();
    tokens[name] = val || (dark ? (darkFallback ?? lightFallback) : lightFallback);
  }
  return tokens;
}
