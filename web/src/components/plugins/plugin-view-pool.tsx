import { useQueryClient } from "@tanstack/react-query";
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useSyncExternalStore, type ReactNode } from "react";
import { MorningViewIframe } from "@/components/plugins/morning-view-iframe";
import type { Channel, Principal, Schemas } from "@/lib/api";
import { canReadChannel, useSession } from "@/lib/auth";
import { channelKeys, hasCustomChannelView, useChannels } from "@/lib/channels";
import { useEvents } from "@/lib/events";
import { refreshLive } from "@/lib/live-cache";
import {
  buildViewDocumentUrl, contextEqual, currentHostColorScheme, DEFAULT_HANDSHAKE_TIMEOUT_MS, DEFAULT_IDLE_TIMEOUT_MS,
  extractPluginStylesFromHTML, MAX_POOLED_ASIDE_VIEWS, MAX_POOLED_MAIN_VIEWS,
  useStatelessView, type InvokePluginActionRequest, type PluginViewContext, type PublishedViewContext,
  type ViewHeaderActionEvent, type ViewHeaderSpec, type ViewPoolZone, type ViewRouteHost, type ViewRuntimeStatus, type ViewTarget,
} from "@/lib/plugin-session";
import { canAccessPluginViews, useVisiblePluginCatalog, type VisiblePluginEntry } from "@/lib/plugins";
import { cn } from "@/lib/utils";

type ChannelUIAsset = Schemas["http.ChannelUIAssetResp"];
export interface PoolRect { top: number; left: number; width: number; height: number }

export interface PooledViewSnapshot {
  status: ViewRuntimeStatus;
  error: string;
  logs: string[];
  clearLogs: () => void;
  hasUpdate: boolean;
  publishedContext: PublishedViewContext | null;
  insertDraft: (text: string) => Promise<boolean>;
  header: ViewHeaderSpec | null;
  dispatchAction: (event: ViewHeaderActionEvent) => void;
  visualReady: boolean;
}

interface EntryHandlers {
  onOpenRecord?: (rowID: string, tableID: string) => void;
  onSubnavOpenChange?: (open: boolean) => void;
  onInsertDraft?: (text: string, opts?: { channelID?: string; sessionID?: string }) => boolean | void | Promise<boolean | void>;
  onInvokeAction?: (invocation: InvokePluginActionRequest) => void | Promise<void>;
}

interface PoolEntry {
  key: string;
  zone: ViewPoolZone;
  routeHost?: ViewRouteHost;
  target: ViewTarget;
  iframeTitle: string;
  hostLabel?: string;
  context: PluginViewContext;
  handshakeTimeoutMs: number;
  idleTimeoutMs: number;
  pinned: boolean;
  hasInvokeAction: boolean;
  allowedTableIDs?: readonly string[];
  allowTableWrite?: boolean;
  hasOpenRecord: boolean;
  reloadCount: number;
  lastUsedAt: number;
  active: boolean;
}

export interface ActivateConfig extends EntryHandlers {
  key: string;
  zone?: ViewPoolZone;
  routeHost?: ViewRouteHost;
  target: ViewTarget;
  iframeTitle: string;
  hostLabel?: string;
  context: PluginViewContext;
  handshakeTimeoutMs: number;
  idleTimeoutMs: number;
  pinned: boolean;
  rect: PoolRect | null;
  allowedTableIDs?: readonly string[];
  allowTableWrite?: boolean;
}

export interface PoolSyncPatch extends EntryHandlers {
  target?: ViewTarget;
  context?: PluginViewContext;
  routeHost?: ViewRouteHost;
  pinned?: boolean;
  allowedTableIDs?: readonly string[];
  allowTableWrite?: boolean;
}

export interface PoolController {
  activate: (config: ActivateConfig) => void;
  sync: (key: string, patch: PoolSyncPatch) => void;
  updateRect: (key: string, rect: PoolRect | null) => void;
  deactivate: (key: string) => void;
  reload: (key: string, nextTarget?: ViewTarget) => void;
  getSnapshot: (key: string) => PooledViewSnapshot | undefined;
  subscribe: (listener: () => void) => () => void;
}

const PluginViewPoolContext = createContext<PoolController | null>(null);
export const usePluginViewPool = () => useContext(PluginViewPoolContext);

export function buildViewPoolKey(target: ViewTarget, scopeKey?: string): string {
  const base = target.kind === "plugin" ? `plugin::${target.name}::${target.entryID}::${target.reference ?? ""}` : `channel::${target.channelID}`;
  return scopeKey ? `${base}::${scopeKey}` : base;
}

const listEq = (a?: readonly string[], b?: readonly string[]) =>
  a === b || (Boolean(a && b) && a!.length === b!.length && a!.every((v, i) => v === b![i]));
const hostEq = (a?: ViewRouteHost, b?: ViewRouteHost) =>
  a === b || (Boolean(a && b) && a!.kind === b!.kind && (a!.kind !== "channel" || (b!.kind === "channel" && a!.channelID === b!.channelID)));
const targetEq = (a: ViewTarget, b: ViewTarget) =>
  a.kind === b.kind && a.sha === b.sha && (a.kind === "plugin" && b.kind === "plugin"
    ? a.name === b.name && a.entryID === b.entryID && a.reference === b.reference
    : a.kind === "channel" && b.kind === "channel" && a.channelID === b.channelID && (a.entrySHA256 ?? a.sha) === (b.entrySHA256 ?? b.sha) && a.documentRef === b.documentRef && a.assets === b.assets && listEq(a.capabilities, b.capabilities));
const rectEq = (a: PoolRect | null, b: PoolRect | null) =>
  a === b || (Boolean(a && b) && a!.top === b!.top && a!.left === b!.left && a!.width === b!.width && a!.height === b!.height);

function applyWrapperStyle(el: HTMLDivElement, active: boolean, zone: ViewPoolZone, rect: PoolRect | null): void {
  if (active && rect && rect.width > 0 && rect.height > 0) {
    Object.assign(el.style, { display: "", position: "fixed", top: `${rect.top}px`, left: `${rect.left}px`, width: `${rect.width}px`, height: `${rect.height}px`, zIndex: zone === "aside" ? "41" : "10" });
  } else {
    Object.assign(el.style, { display: "none", position: "", top: "", left: "", width: "", height: "", zIndex: "" });
  }
}

const noop = () => {};
const noopDraft = () => Promise.resolve(false);

class PluginViewPoolStore implements PoolController {
  private entries: PoolEntry[] = [];
  private readonly rects = new Map<string, PoolRect | null>();
  private readonly wrappers = new Map<string, HTMLDivElement>();
  private readonly meta = new Map<string, { active: boolean; zone: ViewPoolZone }>();
  private readonly snapshots = new Map<string, PooledViewSnapshot>();
  private readonly handlers = new Map<string, EntryHandlers>();
  private readonly timers = new Map<string, number>();
  private readonly entryListeners = new Set<() => void>();
  private readonly snapshotListeners = new Set<() => void>();
  private readonly cssUpdaters = new Map<string, (css: string) => boolean>();
  private pluginDigests = new Map<string, string>();
  private lastUsed = 0;

  readonly getEntries = () => this.entries;
  readonly subscribeEntries = (fn: () => void) => { this.entryListeners.add(fn); return () => { this.entryListeners.delete(fn); }; };
  readonly subscribe = (fn: () => void) => { this.snapshotListeners.add(fn); return () => { this.snapshotListeners.delete(fn); }; };
  readonly getSnapshot = (key: string) => this.snapshots.get(key);
  readonly getHandlers = (key: string) => this.handlers.get(key);

  private emitEntries() { this.entryListeners.forEach((fn) => fn()); }
  private emitSnapshots() { this.snapshotListeners.forEach((fn) => fn()); }
  private nextUsedAt() { const n = Date.now(); this.lastUsed = n > this.lastUsed ? n : this.lastUsed + 1; return this.lastUsed; }
  private clearTimer(key: string) { const t = this.timers.get(key); if (t !== undefined) { window.clearTimeout(t); this.timers.delete(key); } }

  private dropMeta(key: string) {
    this.clearTimer(key);
    this.rects.delete(key); this.wrappers.delete(key); this.meta.delete(key); this.snapshots.delete(key); this.handlers.delete(key); this.cssUpdaters.delete(key);
  }

  registerCSSUpdater(key: string, fn: ((css: string) => boolean) | null) {
    if (fn) this.cssUpdaters.set(key, fn);
    else this.cssUpdaters.delete(key);
  }

  applyLiveCSSUpdate(pluginName: string, nextSha: string) {
    for (const item of this.entries) {
      if (item.target.kind !== "plugin" || item.target.name !== pluginName || !item.active) continue;
      const updater = this.cssUpdaters.get(item.key);
      if (!updater) continue;
      const url = buildViewDocumentUrl(item.target, nextSha, currentHostColorScheme());
      void fetch(url, { credentials: "same-origin" })
        .then((res) => (res.ok ? res.text() : ""))
        .then((html) => {
          if (!html) return;
          const css = extractPluginStylesFromHTML(html);
          updater(css);
        })
        .catch(() => {});
    }
  }

  private syncDomStyle(key: string) {
    const el = this.wrappers.get(key); const m = this.meta.get(key);
    if (el && m) applyWrapperStyle(el, m.active, m.zone, this.rects.get(key) ?? null);
  }

  mountWrapper(key: string, el: HTMLDivElement, active: boolean, zone: ViewPoolZone) {
    this.wrappers.set(key, el); this.meta.set(key, { active, zone });
    applyWrapperStyle(el, active, zone, this.rects.get(key) ?? null);
  }
  unmountWrapper(key: string, el: HTMLDivElement) { if (this.wrappers.get(key) === el) this.wrappers.delete(key); }
  setSnapshot(key: string, snapshot: PooledViewSnapshot) { this.snapshots.set(key, snapshot); this.emitSnapshots(); }

  readonly updateRect = (key: string, rect: PoolRect | null) => {
    if (!rectEq(this.rects.get(key) ?? null, rect)) { this.rects.set(key, rect); this.syncDomStyle(key); }
  };

  readonly activate = (c: ActivateConfig) => {
    const zone: ViewPoolZone = c.zone ?? "main";
    this.clearTimer(c.key);
    this.rects.set(c.key, c.rect);
    this.meta.set(c.key, { active: true, zone });
    this.syncDomStyle(c.key);
    this.handlers.set(c.key, { onOpenRecord: c.onOpenRecord, onSubnavOpenChange: c.onSubnavOpenChange, onInsertDraft: c.onInsertDraft, onInvokeAction: c.onInvokeAction });
    const now = this.nextUsedAt();
    const fields = {
      zone, routeHost: c.routeHost, target: c.target, iframeTitle: c.iframeTitle, hostLabel: c.hostLabel,
      context: c.context, handshakeTimeoutMs: c.handshakeTimeoutMs ?? DEFAULT_HANDSHAKE_TIMEOUT_MS,
      idleTimeoutMs: c.idleTimeoutMs ?? DEFAULT_IDLE_TIMEOUT_MS, pinned: c.pinned,
      hasInvokeAction: Boolean(c.onInvokeAction), allowedTableIDs: c.allowedTableIDs,
      allowTableWrite: c.allowTableWrite, hasOpenRecord: Boolean(c.onOpenRecord), lastUsedAt: now, active: true,
    };
    const idx = this.entries.findIndex((i) => i.key === c.key);
    let next: PoolEntry[] = idx >= 0
      ? this.entries.map((i, k) => (k === idx ? { ...i, ...fields } : i.zone === zone ? { ...i, active: false } : i))
      : [...this.entries.map((i) => (i.zone === zone ? { ...i, active: false } : i)), { key: c.key, reloadCount: 0, ...fields }];

    const cap = zone === "aside" ? MAX_POOLED_ASIDE_VIEWS : MAX_POOLED_MAIN_VIEWS;
    while (next.filter((i) => i.zone === zone).length > cap) {
      const inactive = next.filter((i) => i.zone === zone && !i.active);
      if (!inactive.length) break;
      const nonPinned = inactive.filter((i) => !i.pinned);
      const victim = (nonPinned.length ? nonPinned : inactive).sort((a, b) => a.lastUsedAt - b.lastUsedAt)[0];
      this.dropMeta(victim.key);
      next = next.filter((i) => i.key !== victim.key);
    }
    this.entries = next;
    this.emitEntries();
  };

  readonly sync = (key: string, p: PoolSyncPatch) => {
    this.handlers.set(key, { onOpenRecord: p.onOpenRecord, onSubnavOpenChange: p.onSubnavOpenChange, onInsertDraft: p.onInsertDraft, onInvokeAction: p.onInvokeAction });
    if (p.pinned) this.clearTimer(key);
    const idx = this.entries.findIndex((i) => i.key === key);
    if (idx < 0) return;
    const cur = this.entries[idx];
    const hasInvokeAction = Boolean(p.onInvokeAction), hasOpenRecord = Boolean(p.onOpenRecord);
    if (
      (p.target === undefined || targetEq(cur.target, p.target)) &&
      (p.context === undefined || contextEqual(cur.context, p.context)) &&
      hostEq(cur.routeHost, p.routeHost) &&
      (p.pinned === undefined || cur.pinned === p.pinned) &&
      listEq(cur.allowedTableIDs, p.allowedTableIDs) &&
      cur.allowTableWrite === p.allowTableWrite &&
      cur.hasInvokeAction === hasInvokeAction && cur.hasOpenRecord === hasOpenRecord
    ) return;
    const next = [...this.entries];
    next[idx] = { ...cur, ...(p.target ? { target: p.target } : {}), ...(p.context ? { context: p.context } : {}), routeHost: p.routeHost, ...(p.pinned !== undefined ? { pinned: p.pinned } : {}), allowedTableIDs: p.allowedTableIDs, allowTableWrite: p.allowTableWrite, hasInvokeAction, hasOpenRecord };
    this.entries = next;
    this.emitEntries();
  };

  readonly deactivate = (key: string) => {
    this.handlers.delete(key);
    const target = this.entries.find((i) => i.key === key);
    if (!target) return;
    if (target.idleTimeoutMs <= 0 && !target.pinned) {
      this.dropMeta(key);
      this.entries = this.entries.filter((i) => i.key !== key);
      this.emitEntries(); this.emitSnapshots();
      return;
    }
    if (!target.pinned && target.idleTimeoutMs > 0) {
      this.clearTimer(key);
      this.timers.set(key, window.setTimeout(() => {
        this.dropMeta(key);
        const next = this.entries.filter((i) => i.key !== key);
        if (next.length !== this.entries.length) { this.entries = next; this.emitEntries(); }
        this.emitSnapshots();
      }, target.idleTimeoutMs));
    }
    this.entries = this.entries.map((i) => (i.key === key ? { ...i, active: false, lastUsedAt: Date.now() } : i));
    this.emitEntries();
  };

  readonly reload = (key: string, nextTarget?: ViewTarget) => {
    this.clearTimer(key);
    this.snapshots.set(key, { status: "loading", error: "", logs: [], clearLogs: noop, hasUpdate: false, publishedContext: null, insertDraft: noopDraft, header: null, dispatchAction: noop, visualReady: false });
    this.entries = this.entries.map((i) => (i.key === key ? { ...i, target: nextTarget ?? i.target, reloadCount: i.reloadCount + 1, lastUsedAt: Date.now() } : i));
    this.emitEntries(); this.emitSnapshots();
  };

  reconcilePlugins(catalog: readonly VisiblePluginEntry[]) {
    const digests = new Map<string, string>(), declared = new Map<string, Set<string>>();
    for (const pkg of catalog) {
      if (pkg.enabled && pkg.ui?.digest) {
        digests.set(pkg.name, pkg.ui.digest);
        declared.set(pkg.name, new Set([...(pkg.ui.pages ?? []).map((p) => p.id), ...(pkg.ui.panels ?? []).map((p) => p.id)]));
      }
    }
    const removed = new Set<string>(), changed = new Set<string>();
    for (const [name, old] of this.pluginDigests) {
      const cur = digests.get(name);
      if (cur === undefined) removed.add(name); else if (cur !== old) changed.add(name);
    }
    this.pluginDigests = digests;
    let mutated = false;
    const kept: PoolEntry[] = [];
    for (const item of this.entries) {
      if (item.target.kind !== "plugin") { kept.push(item); continue; }
      const ids = declared.get(item.target.name);
      if (removed.has(item.target.name) || (ids && !ids.has(item.target.entryID))) { this.dropMeta(item.key); mutated = true; continue; }
      if (changed.has(item.target.name)) {
        if (!item.active) { this.dropMeta(item.key); mutated = true; continue; }
        const sha = digests.get(item.target.name);
        if (sha && sha !== item.target.sha) { mutated = true; kept.push({ ...item, target: { ...item.target, sha } }); continue; }
      }
      kept.push(item);
    }
    if (mutated) { this.entries = kept; this.emitEntries(); }
    if (removed.size > 0 || changed.size > 0) this.emitSnapshots();
  }

  reconcileChannels(channels: readonly Channel[]) {
    const manifests = new Map<string, { sha: string; entrySHA256: string; assets?: Record<string, ChannelUIAsset>; documentRef?: string; header?: "view"; capabilities?: readonly ("media")[] }>();
    for (const ch of channels) {
      if (hasCustomChannelView(ch)) {
        const ui = ch.uiManifest.ui;
        const sha = ui.bundle && ui.bundleSHA256 ? ui.bundleSHA256 : ui.sha256;
        const capabilities = ui.capabilities?.media ? (["media"] as const) : undefined;
        manifests.set(ch.id, { sha, entrySHA256: ui.sha256, assets: ui.assets, documentRef: ui.document, header: ui.header, ...(capabilities ? { capabilities } : {}) });
      }
    }
    let mutated = false;
    const kept: PoolEntry[] = [];
    for (const item of this.entries) {
      if (item.target.kind !== "channel") { kept.push(item); continue; }
      const latest = manifests.get(item.target.channelID);
      if (!latest) { this.dropMeta(item.key); mutated = true; continue; }
      if (latest.sha !== item.target.sha || latest.entrySHA256 !== (item.target.entrySHA256 ?? item.target.sha)) {
        if (!item.active) { this.dropMeta(item.key); mutated = true; continue; }
        mutated = true;
        kept.push({ ...item, target: { kind: "channel", channelID: item.target.channelID, ...latest } });
        continue;
      }
      kept.push(item);
    }
    if (mutated) { this.entries = kept; this.emitEntries(); }
    this.emitSnapshots();
  }

  clearAll() {
    this.timers.forEach((t) => window.clearTimeout(t));
    this.timers.clear(); this.rects.clear(); this.wrappers.clear(); this.meta.clear();
    this.snapshots.clear(); this.handlers.clear(); this.pluginDigests.clear();
    if (this.entries.length > 0) { this.entries = []; this.emitEntries(); }
    this.emitSnapshots();
  }

  reconcilePrincipal(user: Principal | undefined, canViewPlugins: boolean) {
    let mutated = false;
    const kept: PoolEntry[] = [];
    for (const item of this.entries) {
      if ((item.target.kind === "plugin" && !canViewPlugins) || (item.target.kind === "channel" && user && !canReadChannel(user, item.target.channelID))) {
        this.dropMeta(item.key); mutated = true; continue;
      }
      kept.push(item);
    }
    if (mutated) { this.entries = kept; this.emitEntries(); this.emitSnapshots(); }
  }

  dispose() { this.timers.forEach((t) => window.clearTimeout(t)); this.timers.clear(); }
}

function PooledViewFrame({ store, entry, allowSuggestions, ownPageIDs }: { store: PluginViewPoolStore; entry: PoolEntry; allowSuggestions: boolean; ownPageIDs?: readonly string[] }) {
  const wrapperRef = useRef<HTMLDivElement>(null);
  const handleSubnav = useCallback((open: boolean) => { store.getHandlers(entry.key)?.onSubnavOpenChange?.(open); }, [store, entry.key]);
  const handleDraft = useCallback((text: string, opts?: { channelID?: string; sessionID?: string }) => store.getHandlers(entry.key)?.onInsertDraft?.(text, opts) ?? false, [store, entry.key]);
  const handleAction = useCallback((inv: InvokePluginActionRequest) => {
    const fn = store.getHandlers(entry.key)?.onInvokeAction;
    if (!fn) throw new Error("Plugin action handler is unavailable.");
    return fn(inv);
  }, [store, entry.key]);
  const handleOpenRecord = useCallback((rowID: string, tableID: string) => { store.getHandlers(entry.key)?.onOpenRecord?.(rowID, tableID); }, [store, entry.key]);

  const view = useStatelessView(entry.target, {
    context: entry.context, visible: entry.active, zone: entry.zone, routeHost: entry.routeHost,
    handshakeTimeoutMs: entry.handshakeTimeoutMs, allowSuggestions, hostLabel: entry.hostLabel, ownPageIDs,
    allowedTableIDs: entry.allowedTableIDs, allowTableWrite: entry.allowTableWrite,
    onOpenRecord: entry.hasOpenRecord ? handleOpenRecord : undefined,
    onInsertDraft: entry.zone === "aside" ? handleDraft : undefined,
    onInvokeAction: entry.target.kind === "channel" || entry.hasInvokeAction ? handleAction : undefined,
    onSubnavOpenChange: handleSubnav,
  });

  useEffect(() => {
    store.registerCSSUpdater(entry.key, view.updateCSS);
    return () => store.registerCSSUpdater(entry.key, null);
  }, [store, entry.key, view.updateCSS]);

  useEffect(() => {
    store.setSnapshot(entry.key, {
      status: view.status, error: view.error, logs: view.logs, clearLogs: view.clearLogs, hasUpdate: view.hasUpdate,
      publishedContext: view.publishedContext, insertDraft: view.insertDraft, header: view.header, dispatchAction: view.dispatchAction, visualReady: view.visualReady,
    });
  }, [store, entry.key, view.status, view.error, view.logs, view.clearLogs, view.hasUpdate, view.publishedContext, view.insertDraft, view.header, view.dispatchAction, view.visualReady]);

  useLayoutEffect(() => {
    const el = wrapperRef.current;
    if (!el) return;
    store.mountWrapper(entry.key, el, entry.active, entry.zone);
    return () => store.unmountWrapper(entry.key, el);
  }, [store, entry.key, view.documentUrl, entry.active, entry.zone]);

  if (!view.documentUrl) return null;
  const capabilities = entry.target.kind === "channel" ? entry.target.capabilities : undefined;
  return (
    <div ref={wrapperRef} data-plugin-pool-entry={entry.key} data-plugin-zone={entry.zone} data-plugin-active={entry.active ? "true" : "false"}>
      <MorningViewIframe frameKey={view.frameKey} iframeRef={view.iframe} title={entry.iframeTitle} src={view.documentUrl} capabilities={capabilities} onLoad={view.onLoad} className={cn("h-full w-full border-0 bg-background transition-opacity duration-150", view.visualReady ? "opacity-100" : "opacity-0")} />
    </div>
  );
}

/** Maintains per-zone warm sandboxed iframes via an external store (`useSyncExternalStore`) with 0 geometry re-renders. */
export function PluginViewPoolProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const { user, isAdmin } = useSession();
  const authenticated = Boolean(user || isAdmin);
  const canViewPlugins = canAccessPluginViews(user, isAdmin);
  const principalKey = user ? `${user.kind}:${user.apiKeyID ?? ""}:${user.admin ? "1" : "0"}` : isAdmin ? "admin" : "";

  const storeRef = useRef<PluginViewPoolStore | null>(null);
  if (!storeRef.current) storeRef.current = new PluginViewPoolStore();
  const store = storeRef.current;

  const entries = useSyncExternalStore(store.subscribeEntries, store.getEntries, store.getEntries);
  const prevPrincipalRef = useRef(principalKey);

  const hasChannelEntries = entries.some((i) => i.target.kind === "channel");
  const hasPluginEntries = entries.some((i) => i.target.kind === "plugin");
  const refreshChannels = useCallback(() => { refreshLive(queryClient, { queryKey: channelKeys.all() }); }, [queryClient]);
  useEvents((e) => {
    if (e.type.startsWith("channel.") && hasChannelEntries) refreshChannels();
    if (e.type === "plugin.changed" && hasPluginEntries && e.data && typeof e.data === "object") {
      const data = e.data as { name?: string; uiDigest?: string; cssOnly?: boolean };
      if (data.cssOnly && data.name && data.uiDigest) {
        store.applyLiveCSSUpdate(data.name, data.uiDigest);
      }
    }
  }, refreshChannels, authenticated && (hasChannelEntries || hasPluginEntries));

  const pluginCatalog = useVisiblePluginCatalog({ isAdmin, user, enabled: authenticated && canViewPlugins });
  const ownPageIDsByPlugin = useMemo(() => {
    const map = new Map<string, string[]>();
    for (const pkg of pluginCatalog.data ?? []) if (pkg.enabled && pkg.ui?.pages?.length) map.set(pkg.name, pkg.ui.pages.map((p) => p.id));
    return map;
  }, [pluginCatalog.data]);

  useEffect(() => { if (pluginCatalog.data) store.reconcilePlugins(pluginCatalog.data); }, [store, pluginCatalog.data]);
  const channelCatalog = useChannels(authenticated);
  useEffect(() => { if (channelCatalog.data) store.reconcileChannels(channelCatalog.data); }, [store, channelCatalog.data]);
  useEffect(() => {
    const prev = prevPrincipalRef.current;
    prevPrincipalRef.current = principalKey;
    if (!authenticated || (prev !== "" && prev !== principalKey)) { store.clearAll(); return; }
    store.reconcilePrincipal(user, canViewPlugins);
  }, [store, authenticated, canViewPlugins, principalKey, user]);
  useEffect(() => () => store.dispose(), [store]);

  return (
    <PluginViewPoolContext.Provider value={store}>
      {children}
      {entries.map((entry) => (
        <PooledViewFrame
          key={`${entry.key}#${entry.reloadCount}`}
          store={store}
          entry={entry}
          allowSuggestions={isAdmin}
          ownPageIDs={entry.target.kind === "plugin" ? ownPageIDsByPlugin.get(entry.target.name) : undefined}
        />
      ))}
    </PluginViewPoolContext.Provider>
  );
}
