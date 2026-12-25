import { toast } from "sonner";
import { isPlainObject } from "../../api";
import { bridgeOpenExternal } from "../../bridge";
import { chatLink, chatTime, pluginMessage } from "../../chat-link";
import { copyTextToClipboard } from "../../clipboard";
import { externalNavigationHref } from "../../utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { runWithActivation } from "../activation";
import {
  BridgeCodeError, isDatabasePluginSlot, isInlineAutoHeightSlot, MAX_COPY_TEXT_LENGTH, MAX_TOAST_MESSAGE_LENGTH,
  normalizeInlinePanelHeight, type BridgeOpContext, type BridgeOpHandler, type RouterLocationSnapshot, type ViewRouteHost,
} from "../types";
import {
  assertContextRevision, FORBIDDEN_IDENTITY_KEYS, HOST_SHORTCUT_EVENTS,
  hostShortcutEventInit, sanitizeAskAssistantOptions, sanitizePublishedContext, sanitizeViewHeader,
  sanitizeViewRouteParams, sanitizeViewRouteSubpath, stripControlChars, validateObjectShape,
} from "../validators";
const INVOKE_ACTION_FORBIDDEN = new Set(["principal"]);

function readSearchParam(loc: RouterLocationSnapshot | undefined, key: string): string | undefined {
  if (loc) {
    const v = loc.search?.[key];
    if (typeof v === "string" && v) return v;
    if (typeof v === "number") return String(v);
    return typeof loc.searchStr === "string" && loc.searchStr ? (new URLSearchParams(loc.searchStr).get(key) ?? undefined) : undefined;
  }
  return typeof window !== "undefined" && window.location.search ? (new URLSearchParams(window.location.search).get(key) ?? undefined) : undefined;
}

async function handleOpenPage(data: Record<string, unknown>, ctx: BridgeOpContext): Promise<Record<string, never>> {
  if (typeof data.pageID !== "string" || !data.pageID.trim()) throw new Error("Missing pageID.");
  const opts = validateObjectShape(data.options, {
    typeError: "openPage options must be a plain object.",
    allowedKeys: ["reference", "plugin", "nodeID", "path", "row"],
    allowChannelID: true,
    forbiddenKeys: new Set(["package", "principal"]),
  });
  const target = data.pageID.trim();
  if ((/^[a-z][a-z0-9+.-]*:\/\//i.test(target) && !target.startsWith("morning://")) || target.includes("..") || target.startsWith("//") || target.startsWith("/admin") || target.startsWith("/settings")) {
    throw new Error(pt("UnsupportedOpError"));
  }
  const ref = typeof opts?.reference === "string" && opts.reference.trim() ? opts.reference.trim() : undefined;
  const row = typeof opts?.row === "string" && opts.row.trim() ? opts.row.trim() : undefined;

  const nodeMatch = /^(?:(node_[^\s/?#]+)|(?:workspace:|doc:|table:|morning:\/\/workspace\/)([^\s?#]+))$/.exec(target);
  if (target === "/workspace" || nodeMatch) {
    const nodeID = nodeMatch ? decodeURIComponent(nodeMatch[1] || nodeMatch[2]) : (typeof opts?.nodeID === "string" && opts.nodeID.trim() ? opts.nodeID.trim() : undefined);
    const path = typeof opts?.path === "string" && opts.path.trim() ? opts.path.trim() : undefined;
    await ctx.navigate({ to: "/workspace", search: { ...(nodeID ? { nodeID } : {}), ...(path ? { path } : {}), ...(row ? { row } : {}) } });
    return {};
  }
  const chMatch = /^(?:\/channels\/|channel:)([^/?#]+)$/.exec(target);
  if (chMatch) { await ctx.navigate({ to: "/channels/$channelID", params: { channelID: decodeURIComponent(chMatch[1]) } }); return {}; }

  const plugMatch = /^(?:\/plugins\/|plugin:)([^/?#]+)\/([^/?#]+)$/.exec(target);
  if (plugMatch) {
    await ctx.navigate({ to: "/plugins/$pluginName/$pageID", params: { pluginName: decodeURIComponent(plugMatch[1]), pageID: decodeURIComponent(plugMatch[2]) }, search: ref ? { reference: ref } : {} });
    return {};
  }
  if (typeof opts?.plugin === "string" && opts.plugin.trim()) {
    await ctx.navigate({ to: "/plugins/$pluginName/$pageID", params: { pluginName: opts.plugin.trim(), pageID: target }, search: ref ? { reference: ref } : {} });
    return {};
  }
  if (ctx.instance.target.kind !== "plugin") throw new Error(pt("UnsupportedOpError"));
  const declared = ctx.live().options?.ownPageIDs;
  if (!declared || !declared.includes(target)) throw new Error(`Unknown plugin page: ${target}`);
  await ctx.navigate({ to: "/plugins/$pluginName/$pageID", params: { pluginName: ctx.instance.target.name, pageID: target }, search: ref ? { reference: ref } : {} });
  return {};
}

export const uiOp: BridgeOpHandler = async (data, ctx) => {
  const action = typeof data.action === "string" ? data.action : "";
  const live = ctx.live();

  if (action === "setHeader") {
    const sanitized = sanitizeViewHeader(data.header);
    if (!sanitized) throw new Error("Header must be a plain object.");
    ctx.setHeader(sanitized);
    return {};
  }
  if (action === "setRoute") {
    if (live.zone === "inline" || isDatabasePluginSlot(live.context.slot)) throw new Error(pt("UnsupportedOpError"));
    const route = validateObjectShape(data.route, {
      required: true,
      typeError: "Route must be a plain object.",
      allowedKeys: ["sessionID", "messageID", "at", "view", "subpath", "params"],
      forbiddenKeys: FORBIDDEN_IDENTITY_KEYS,
    })!;
    const routeOptions = validateObjectShape(data.options, { typeError: "Route options must be a plain object.", allowedKeys: ["replace", "contextRevision"], forbiddenKeys: FORBIDDEN_IDENTITY_KEYS });
    assertContextRevision(routeOptions?.contextRevision, live.context.contextRevision);
    const subpath = sanitizeViewRouteSubpath(route.subpath);
    const params = sanitizeViewRouteParams(route.params);
    if (!live.visible || live.zone !== "main") return {};
    const nextSearch: Record<string, unknown> = {
      session: typeof route.sessionID === "string" && route.sessionID ? route.sessionID : undefined,
      message: typeof route.messageID === "string" && route.messageID ? route.messageID : undefined,
      at: typeof route.at === "string" && route.at ? chatTime(route.at) : undefined,
      view: typeof route.view === "string" && route.view ? route.view : undefined,
      ...(subpath ? { subpath } : {}),
      ...(params ?? {}),
    };
    const loc = ctx.getLocation();
    const keepDef = readSearchParam(loc, "defaultView") === "1" ? { defaultView: "1" as const } : {};
    const host: ViewRouteHost = live.options?.routeHost ?? (ctx.instance.target.kind === "channel" ? { kind: "channel", channelID: ctx.instance.target.channelID } : { kind: "plugin" });
    const replace = Boolean(routeOptions?.replace);
    if (host.kind === "channel") await ctx.navigate({ to: "/channels/$channelID", params: { channelID: host.channelID }, search: { ...nextSearch, ...keepDef }, replace });
    else if (host.kind === "entities" || host.kind === "workspace") await ctx.navigate({ to: host.kind === "entities" ? "/entities" : "/workspace", search: { ...nextSearch, ...keepDef }, replace });
    else if (ctx.instance.target.kind === "plugin") {
      const chID = readSearchParam(loc, "channelID") || live.context.channelID;
      await ctx.navigate({ to: "/plugins/$pluginName/$pageID", params: { pluginName: ctx.instance.target.name, pageID: ctx.instance.target.entryID }, search: { ...(ctx.instance.target.reference ? { reference: ctx.instance.target.reference } : {}), ...(chID ? { channelID: chID } : {}), ...nextSearch }, replace });
    }
    return {};
  }
  if (action === "askAssistant") {
    if (live.context.isAdmin !== true && !live.options?.onAskAssistant) {
      throw new BridgeCodeError("permission_denied", "Assistant access requires administrator privileges.", 403);
    }
    const sourceLabel = ctx.instance.target.kind === "channel" ? `channel:${ctx.instance.target.channelID}` : `plugin:${ctx.instance.target.name}`;
    const sanitized = sanitizeAskAssistantOptions(data.options, sourceLabel);
    if (live.options?.onAskAssistant) {
      await live.options.onAskAssistant(sanitized);
      return {};
    }
    await ctx.navigate({ to: "/assistant", search: { prompt: sanitized.composedPrompt } });
    return {};
  }
  if (action === "setSubnavOpen") {
    if (live.zone === "inline" || isDatabasePluginSlot(live.context.slot)) throw new Error(pt("UnsupportedOpError"));
    if (typeof data.open !== "boolean") throw new Error("Subnav open state must be a boolean.");
    ctx.setSubnavOpen(data.open);
    return {};
  }
  if (action === "setHeight") {
    if (!isInlineAutoHeightSlot(live.context.slot)) throw new Error(pt("UnsupportedOpError"));
    if (typeof data.height !== "number" || !Number.isFinite(data.height)) throw new Error("Height must be a finite number.");
    ctx.setHeight(normalizeInlinePanelHeight(data.height));
    return {};
  }
  if (action === "toast") {
    if (!isPlainObject(data.toast) || typeof data.toast.message !== "string") throw new Error("Toast message must be a non-empty string.");
    const clean = stripControlChars(data.toast.message, false).trim().slice(0, MAX_TOAST_MESSAGE_LENGTH);
    if (!clean) throw new Error("Toast message must be a non-empty string.");
    if (live.visible) {
      const prefix = live.options?.hostLabel || (ctx.instance.target.kind === "channel" ? ctx.instance.target.channelID : ctx.instance.target.name);
      const msg = `${prefix}: ${clean}`;
      if (data.toast.kind === "success") toast.success(msg);
      else if (data.toast.kind === "error") toast.error(msg);
      else toast.info(msg);
    }
    return {};
  }
  if (action === "copyText") {
    if (typeof data.text !== "string" || data.text.length > MAX_COPY_TEXT_LENGTH) throw new Error("Clipboard text must be a string.");
    await copyTextToClipboard(data.text);
    return {};
  }
  if (action === "insertDraft") {
    if (typeof data.text !== "string" || data.text.length > MAX_COPY_TEXT_LENGTH) throw new Error("Draft text must be a string.");
    const opts = validateObjectShape(data.options, { typeError: "Draft options must be a plain object.", allowedKeys: ["sessionID", "contextRevision"], allowChannelID: true });
    const cur = live.context;
    assertContextRevision(opts?.contextRevision, cur.contextRevision);
    const chID = typeof opts?.channelID === "string" && opts.channelID ? opts.channelID : undefined;
    const sesID = typeof opts?.sessionID === "string" && opts.sessionID ? opts.sessionID : undefined;
    if (chID !== undefined && chID !== cur.channelID) throw new BridgeCodeError("stale_context", "Channel context changed before insertDraft ran.");
    if (sesID !== undefined && sesID !== cur.sessionID) throw new BridgeCodeError("stale_context", "Session context changed before insertDraft ran.");
    const handler = live.options?.onInsertDraft;
    if (!handler || (await handler(data.text, { channelID: chID ?? cur.channelID, sessionID: sesID ?? cur.sessionID })) === false) {
      throw new BridgeCodeError("view_not_ready", "Target channel view is not ready to accept a draft");
    }
    return {};
  }
  if (action === "invokeAction") {
    const cur = live.context;
    if (cur.isAdmin !== true) throw new BridgeCodeError("permission_denied", "Only administrators can invoke plugin actions.");
    if (typeof data.actionID !== "string" || !data.actionID.trim()) throw new Error("Missing actionID.");
    const payload = validateObjectShape(data.payload, { typeError: "Action payload must be a plain object.", allowedKeys: ["package", "sessionID", "messageID", "contextRevision"], forbiddenKeys: INVOKE_ACTION_FORBIDDEN });
    assertContextRevision(payload?.contextRevision, cur.contextRevision);
    const channelID = ctx.instance.target.kind === "channel" ? ctx.instance.target.channelID : cur.channelID;
    if (!channelID) throw new Error("Missing channel context.");
    const actionID = data.actionID.trim();
    const pkg = typeof payload?.package === "string" && payload.package.trim() ? payload.package.trim() : undefined;
    const matched = (cur.actions ?? []).find((a) => a.id === actionID && (a.placement === "session.menu" || a.placement === "message.menu") && (!pkg || a.package === pkg));
    if (!matched) throw new BridgeCodeError("not_found", `Unknown plugin action: ${actionID}`);
    const handler = live.options?.onInvokeAction;
    if (!handler) throw new BridgeCodeError("unavailable", "Plugin action handler is unavailable.");
    const sessionID = typeof payload?.sessionID === "string" && payload.sessionID.trim() ? payload.sessionID.trim() : cur.sessionID;
    const messageID = typeof payload?.messageID === "string" && payload.messageID.trim() ? payload.messageID.trim() : undefined;
    await handler({ actionID: matched.id, package: matched.package, channelID, ...(sessionID ? { sessionID } : {}), ...(messageID ? { messageID } : {}) });
    return {};
  }
  if (action === "openPage") return handleOpenPage(data, ctx);
  if (action === "shortcut") {
    if (live.zone === "inline") throw new Error(pt("UnsupportedOpError"));
    if (!live.visible || live.zone !== "main") return {};
    if (typeof data.shortcut !== "string" || !Object.prototype.hasOwnProperty.call(HOST_SHORTCUT_EVENTS, data.shortcut)) throw new Error(pt("UnsupportedOpError"));
    window.dispatchEvent(new KeyboardEvent("keydown", { ...hostShortcutEventInit(data.shortcut as MorningHostShortcut), bubbles: true, cancelable: true }));
    return {};
  }
  if (action === "openMessage") {
    const opts = validateObjectShape(data.options, { typeError: "openMessage options must be a plain object.", allowedKeys: ["peek"], forbiddenKeys: FORBIDDEN_IDENTITY_KEYS });
    if (opts && opts.peek !== undefined && typeof opts.peek !== "boolean") throw new Error("openMessage options.peek must be a boolean.");
    const parsed = pluginMessage(String(data.ref));
    const uri = `morning://channels/${encodeURIComponent(parsed.channelID)}/sessions/${encodeURIComponent(parsed.sessionID)}/messages/${encodeURIComponent(parsed.messageID)}`;
    if (opts?.peek === true && ctx.openEvidence && ctx.openEvidence(uri) !== false) return {};
    await ctx.navigate(chatLink(parsed));
    return {};
  }
  if (action === "openEntity") {
    if (typeof data.identityURI !== "string" || !data.identityURI.trim()) throw new Error("Missing identityURI.");
    await ctx.navigate({ to: "/entities", search: { uri: data.identityURI } });
    return {};
  }
  if (action === "openExternal") {
    const targetUrl = externalNavigationHref(typeof data.url === "string" ? data.url : undefined);
    if (!targetUrl) throw new Error("External URL must use http or https.");
    return runWithActivation(ctx, formatMessage(pt("ViewWantsOpenExternal"), { host: new URL(targetUrl).host }), pt("ViewActionOpen"), async () => {
      const native = bridgeOpenExternal(targetUrl);
      if (native) await native; else window.open(targetUrl, "_blank", "noopener,noreferrer");
      return {};
    });
  }
  if (action === "openRecord") {
    const allowed = live.options?.allowedTableIDs;
    const tableID = Object.hasOwn(data, "tableID") && data.tableID !== undefined ? (typeof data.tableID === "string" ? data.tableID.trim() : "") : live.context.tableID;
    if (ctx.instance.target.kind !== "plugin" || !isDatabasePluginSlot(live.context.slot) || !Array.isArray(allowed) || !tableID || !allowed.includes(tableID)) {
      throw new BridgeCodeError("forbidden_table_scope", "Table access is restricted to the host-bound allowedTableIDs scope.", 403);
    }
    if (typeof data.rowID !== "string" || !data.rowID.trim()) throw new Error("Missing required parameter: rowID");
    const rowID = data.rowID.trim();
    if (live.options?.onOpenRecord) live.options.onOpenRecord(rowID, tableID);
    else await ctx.navigate({ to: "/workspace", search: { nodeID: tableID, row: rowID } });
    return {};
  }
  if (action === "publishContext") {
    if (live.allowSuggestions) ctx.setPublishedContext(sanitizePublishedContext(data.context));
    return {};
  }
  throw new Error(pt("UnsupportedOpError"));
};
