import { toast } from "sonner";
import { ApiError, client, errorMessage, isChannelUpstreamAuthErrorData, isPlainObject } from "../api";
import { channelOf, droppedCountOf, EVENTS_GAP, type CloudEvent } from "../events";
import { maxMemoryUpload, maxUpload, uploadDropError, uploadFile, type UploadSource } from "../file-upload";
import { liveCopy } from "@/locales/operations-copy";
import { cancelPendingActivation } from "./activation";
import { OP_HANDLERS, resolveErrorPolicy } from "./ops";
import {
  BridgeCodeError, buildViewRequestHeaders, collectPluginTheme, computeViewCapabilities, contextEqual,
  DRAFT_INSERT_ACK_TIMEOUT_MS, HEADER_SETTLE_TIMEOUT_MS, isTransferableEnvelope, MAX_BRIDGE_CONCURRENT,
  MAX_QUEUED_OPS, MAX_SEEN_IDS, normalizeContextSnapshot, requiresHeaderSettle, type ActiveUploadRecord,
  type BridgeOpContext, type LoadedViewInstance, type NavigateFn, type PluginViewContext, type PublishedViewContext,
  type ReplyErrorMeta, type RouterLocationSnapshot, type ViewBridgeLiveState, type ViewErrorKey,
  type ViewHeaderActionEvent, type ViewHeaderSpec, type ViewRuntimeStatus, type ViewTarget,
  type ViewUploadFrame, type ViewUploadInfo, type ViewUploadOrigin, type ViewUploadPoint,
} from "./types";
import { isFastLaneMessage, normalizeBridgeMessage } from "./validators";

export interface ViewSessionState {
  closed: boolean;
  staleUpdate: boolean;
  status: ViewRuntimeStatus;
  headerSettled: boolean;
  header: ViewHeaderSpec | null;
  errorKey: ViewErrorKey;
  rawError: string;
  logs: string[];
  publishedContext: PublishedViewContext | null;
  contentHeight: number | null;
  userTyping: boolean;
}

export const createInitialSessionState = (target: ViewTarget | null): ViewSessionState => ({
  closed: false, staleUpdate: false, status: "loading", headerSettled: !requiresHeaderSettle(target),
  header: null, errorKey: "", rawError: "", logs: [], publishedContext: null, contentHeight: null,
  userTyping: false,
});

export interface ViewBridgeHost {
  getIframe(): HTMLIFrameElement | null;
  getLive(): ViewBridgeLiveState;
  getLocation(): RouterLocationSnapshot | undefined;
  navigate: NavigateFn;
  openEvidence?: (uri: string) => boolean | void;
  onInlineFallback?: () => void;
  handshakeTimeoutMs: number;
}

export interface FileDropDetail {
  x: number;
  y: number;
  files?: UploadSource[];
  error?: Parameters<typeof uploadDropError>[0];
}

const VIEW_LOG_LOCATION_RE = /([A-Za-z0-9_./-]+\.[A-Za-z0-9]+:\d+:\d+)/;

function matchesViewKVScope(scope: unknown, target: ViewTarget, viewerKey?: string): boolean {
  if (typeof scope !== "string" || !scope) return false;
  if (target.kind === "channel") return scope === `channel:${target.channelID}`;
  const base = `plugin:${target.name}`;
  if (scope === base || scope === `${base}:shared`) return true;
  return scope.startsWith(`${base}:u:`) && (viewerKey ? scope === `${base}:u:${viewerKey}` : scope.length > base.length + 3);
}

/** Pure TypeScript runtime for one sandboxed view instance (6 primitives, Transferable ArrayBuffer, AbortController, C1 KV). */
export class ViewBridgeSession {
  readonly instance: LoadedViewInstance;
  private readonly host: ViewBridgeHost;
  private readonly onStateChange: (state: ViewSessionState) => void;
  private state: ViewSessionState;
  private active = false;
  private loads = 0;
  private port: MessagePort | null = null;
  private ready = false;
  private headerReceived = false;
  private activationSpent = false;
  private inlineFallbackTriggered = false;
  private lastSentContext: PluginViewContext | null = null;
  private pendingReconnect = false;
  private handshakeTimer: number | undefined;
  private headerSettleTimer: number | undefined;
  private watchRenewTimer: number | undefined;
  private themeObserver: MutationObserver | null = null;
  private colorSchemeMedia: MediaQueryList | null = null;
  private readonly uploads = new Map<string, ActiveUploadRecord>();
  private readonly inFlightControllers = new Map<string, AbortController>();
  private readonly queuedRequests = new Map<string, { run: () => void; cancel: () => void }>();
  private uploadSeq = 0;
  private readonly pendingDraftAcks = new Map<string, { resolve: (inserted: boolean) => void; timer: number }>();
  private draftAckSeq = 0;

  constructor(instance: LoadedViewInstance, host: ViewBridgeHost, onStateChange: (state: ViewSessionState) => void) {
    this.instance = instance;
    this.host = host;
    this.onStateChange = onStateChange;
    this.state = createInitialSessionState(instance.target);
  }

  getState(): ViewSessionState { return this.state; }
  private patchState(partial: Partial<ViewSessionState>): void { this.state = { ...this.state, ...partial }; this.onStateChange(this.state); }
  private postChannelEvent(value: Record<string, unknown>): void {
    this.port?.postMessage({ type: "morning-plugin", event: "channel.event", value });
  }

  start(): void {
    if (this.active) return;
    this.active = true;
    this.ready = this.headerReceived = this.activationSpent = this.inlineFallbackTriggered = false;
    this.lastSentContext = null;
    this.loads = 0;
    const live = this.host.getLive();
    if (live.visible) live.options?.onHeaderChange?.(null);

    window.addEventListener("keydown", this.onWindowKeyDown);
    window.addEventListener("message", this.onWindowMessage);
    this.themeObserver = new MutationObserver(this.pushTheme);
    this.themeObserver.observe(window.document.documentElement, { attributes: true, attributeFilter: ["class", "style"] });
    this.colorSchemeMedia = window.matchMedia?.("(prefers-color-scheme: dark)") ?? null;
    this.colorSchemeMedia?.addEventListener?.("change", this.pushTheme);
    document.addEventListener("visibilitychange", this.onHostVisibilityChange);

    if (this.host.handshakeTimeoutMs > 0) {
      this.handshakeTimer = window.setTimeout(() => { if (this.active && !this.ready) this.failClosed("HandshakeTimeoutDescription"); }, this.host.handshakeTimeoutMs);
    }
    if (this.instance.target.kind === "plugin") {
      const pluginName = this.instance.target.name;
      const renewMs = live.options?.watchRenewIntervalMs ?? 4 * 60 * 1000;
      if (renewMs > 0) {
        this.watchRenewTimer = window.setInterval(() => {
          if (!this.active) return;
          void client
            .GET("/api/v1/views/plugin/{name}/config", { params: { path: { name: pluginName } } })
            .catch(() => {});
        }, renewMs);
      }
    }
  }

  dispose(): void {
    this.active = this.ready = false;
    this.lastSentContext = null;
    cancelPendingActivation(this);
    if (this.handshakeTimer !== undefined) { window.clearTimeout(this.handshakeTimer); this.handshakeTimer = undefined; }
    if (this.headerSettleTimer !== undefined) { window.clearTimeout(this.headerSettleTimer); this.headerSettleTimer = undefined; }
    if (this.watchRenewTimer !== undefined) { window.clearInterval(this.watchRenewTimer); this.watchRenewTimer = undefined; }
    this.queuedRequests.clear();
    this.inFlightControllers.forEach((c) => c.abort()); this.inFlightControllers.clear();
    this.uploads.forEach((r) => r.controller.abort()); this.uploads.clear();
    this.pendingDraftAcks.forEach((a) => { window.clearTimeout(a.timer); a.resolve(false); }); this.pendingDraftAcks.clear();
    this.themeObserver?.disconnect(); this.themeObserver = null;
    this.colorSchemeMedia?.removeEventListener?.("change", this.pushTheme); this.colorSchemeMedia = null;
    document.removeEventListener("visibilitychange", this.onHostVisibilityChange);
    window.removeEventListener("keydown", this.onWindowKeyDown);
    window.removeEventListener("message", this.onWindowMessage);
    this.port?.close(); this.port = null;
  }

  failClosed(nextErrorKey: ViewErrorKey, nextRawError = ""): void {
    this.dispose();
    const live = this.host.getLive();
    if (live.visible) live.options?.onHeaderChange?.(null);
    this.patchState({ header: null, errorKey: nextErrorKey, rawError: nextRawError, closed: true, status: "error" });
  }

  handleIframeLoad(): void { if (++this.loads > 1) this.failClosed("NavigationClosedError"); }
  clearLogs(): void { if (this.state.logs.length > 0) this.patchState({ logs: [] }); }
  clearPublishedContext(): void { if (this.state.publishedContext !== null) this.patchState({ publishedContext: null }); }

  syncVisibility(visible: boolean): void {
    if (!visible) cancelPendingActivation(this);
    if (!this.port || !this.ready) return;
    this.port.postMessage({ type: "morning-plugin", event: "visibility", value: visible ? "visible" : "hidden" });
    if (visible) this.pushTheme();
  }

  syncContext(context: PluginViewContext): void {
    if (!this.port || !this.ready) return;
    const snapshot = normalizeContextSnapshot(this.instance.target, context);
    if (contextEqual(this.lastSentContext, snapshot)) return;
    this.lastSentContext = snapshot;
    const live = this.host.getLive();
    const capabilities = computeViewCapabilities(
      this.instance.target, snapshot, live.allowSuggestions, Boolean(live.options?.onInsertDraft),
      Boolean(live.options?.onInvokeAction), live.zone, live.options?.allowedTableIDs, live.options?.allowTableWrite,
      Boolean(live.options?.onAskAssistant),
    );
    this.port.postMessage({ type: "morning-plugin", event: "context", value: snapshot, capabilities });
  }

  insertDraft(text: string): Promise<boolean> {
    if (!this.host.getLive().allowSuggestions || !this.port || !this.ready || typeof text !== "string") return Promise.resolve(false);
    const ackID = `draft-ack-${++this.draftAckSeq}`;
    return new Promise<boolean>((resolve) => {
      const timer = window.setTimeout(() => { if (this.pendingDraftAcks.delete(ackID)) resolve(false); }, DRAFT_INSERT_ACK_TIMEOUT_MS);
      this.pendingDraftAcks.set(ackID, { resolve, timer });
      try { this.port?.postMessage({ type: "morning-plugin", event: "draft.insert", value: text, ackID }); }
      catch { if (this.pendingDraftAcks.delete(ackID)) { window.clearTimeout(timer); resolve(false); } }
    });
  }

  dispatchAction(event: ViewHeaderActionEvent): void { if (this.port && this.ready) this.port.postMessage({ type: "morning-plugin", event: "ui.action", value: event }); }

  updateCSS(cssText: string): boolean {
    if (!this.port || !this.ready || typeof cssText !== "string") return false;
    this.port.postMessage({ type: "morning-plugin", event: "css.update", value: cssText });
    return true;
  }

  recentErrors(limit = 20): string[] {
    if (this.state.logs.length <= limit) return [...this.state.logs];
    return this.state.logs.slice(-limit);
  }

  handleCloudEvent(event: CloudEvent): void {
    if (!this.port || !this.ready) return;
    if (event.type === EVENTS_GAP) {
      this.pendingReconnect = false;
      this.postChannelEvent({ id: event.id, type: "morning.resync", time: event.time, data: { reason: "gap", dropped: droppedCountOf(event) } });
      return;
    }
    if (event.type === "view.kv_changed" && isPlainObject(event.data)) {
      if (!matchesViewKVScope(event.data.scope, this.instance.target, this.host.getLive().options?.viewerKey)) return;
      const keys = Array.isArray(event.data.keys) ? event.data.keys.filter((k): k is string => typeof k === "string") : undefined;
      this.postChannelEvent({
        id: event.id,
        type: "morning.kv.changed",
        time: event.time,
        data: {
          ...(event.data.key !== undefined ? { key: event.data.key } : {}),
          ...(keys ? { keys } : {}),
          ...(event.data.revision !== undefined ? { revision: event.data.revision } : {}),
          ...(event.data.deleted ? { deleted: true } : {}),
        },
      });
      return;
    }
    if (this.instance.target.kind === "channel") {
      if (channelOf(event) === this.instance.target.channelID) this.postChannelEvent({ id: event.id, type: event.type, time: event.time, data: event.data });
      return;
    }
    if (event.type === "plugin.view_event" && isPlainObject(event.data) && event.data.plugin === this.instance.target.name && typeof event.data.event === "string" && event.data.event) {
      this.postChannelEvent({ id: event.id, type: `plugin.${event.data.event}`, time: event.time, data: event.data.data });
    } else if (event.type === "plugin.config_changed" && isPlainObject(event.data) && event.data.name === this.instance.target.name) {
      this.postChannelEvent({ id: event.id, type: "morning.config.changed", time: event.time, data: {} });
    }
  }

  handleStreamResync(): void {
    if (!this.port || !this.ready) return;
    this.pendingReconnect = true;
    queueMicrotask(() => {
      if (!this.pendingReconnect) return;
      this.pendingReconnect = false;
      if (this.active && this.port && this.ready) this.postChannelEvent({ id: "", type: "morning.resync", data: { reason: "reconnect" } });
    });
  }

  handleFileDrop(detail: FileDropDetail): void {
    const live = this.host.getLive(), frame = this.host.getIframe();
    if (!live.visible || live.zone !== "main" || this.instance.target.kind !== "channel" || !this.ready || !frame || !live.context.canWrite) return;
    const rect = frame.getBoundingClientRect();
    if (detail.x < rect.left || detail.x > rect.right || detail.y < rect.top || detail.y > rect.bottom) return;
    if (detail.error) { toast.error(liveCopy(() => uploadDropError(detail.error))); return; }
    const point: ViewUploadPoint = { x: detail.x - rect.left, y: detail.y - rect.top };
    const headers = buildViewRequestHeaders(this.instance.target, live);
    for (const file of detail.files ?? []) {
      try { this.startUpload(file, "drop", headers, point); } catch (err) { toast.error(liveCopy(() => errorMessage(err))); }
    }
  }

  private emitUploadFrame(frame: ViewUploadFrame): void { if (this.port && this.ready) this.port.postMessage({ type: "morning-plugin", event: "files.upload", value: frame }); }

  private startUpload(source: UploadSource, origin: ViewUploadOrigin, headers?: Record<string, string>, point?: ViewUploadPoint): ViewUploadInfo {
    if (source.size > maxUpload) throw new Error("File exceeds maximum upload size.");
    if (window.morningBridge && source instanceof File && source.size > maxMemoryUpload) throw new Error("File exceeds maximum memory upload size.");
    const uploadID = `up_${++this.uploadSeq}`;
    const info: ViewUploadInfo = { uploadID, name: source.name, size: source.size, ...(source instanceof File && source.type ? { mimeType: source.type } : {}) };
    const meta = point ? { origin, point } : { origin };
    const controller = new AbortController();
    this.uploads.set(uploadID, { controller, info, ...meta });
    this.emitUploadFrame({ ...info, ...meta, status: "uploading", loaded: 0, total: source.size });
    void uploadFile(
      source, controller.signal, undefined,
      (loaded, total) => { if (!controller.signal.aborted) this.emitUploadFrame({ ...info, ...meta, status: "uploading", loaded, total }); },
      headers,
    ).then((res) => {
      if (controller.signal.aborted) return;
      const total = res.size ?? source.size;
      this.emitUploadFrame({ ...info, ...meta, mimeType: res.mimeType ?? info.mimeType, size: total, status: "ready", loaded: total, total, file: { ref: res.ref ?? "", name: source.name, mimeType: res.mimeType, size: res.size } });
    }).catch((err) => {
      if (!controller.signal.aborted) this.emitUploadFrame({ ...info, ...meta, status: "error", loaded: 0, total: source.size, error: errorMessage(err) });
    }).finally(() => { this.uploads.delete(uploadID); });
    return info;
  }

  private cancelUpload(uploadID: string): void {
    const rec = this.uploads.get(uploadID);
    if (!rec) return;
    this.uploads.delete(uploadID);
    rec.controller.abort();
    this.emitUploadFrame({ ...rec.info, origin: rec.origin, ...(rec.point ? { point: rec.point } : {}), status: "canceled", loaded: 0, total: rec.info.size });
  }

  private takeHostUserActivation(): boolean {
    const active = typeof navigator !== "undefined" && (navigator as Navigator & { userActivation?: { isActive?: boolean } }).userActivation?.isActive === true;
    if (!active) { this.activationSpent = false; return false; }
    const frame = this.host.getIframe();
    if (!this.host.getLive().visible || !frame || document.activeElement !== frame || this.activationSpent) return false;
    this.activationSpent = true;
    return true;
  }

  private readonly pushTheme = (): void => { this.port?.postMessage({ type: "morning-plugin", event: "theme", value: collectPluginTheme() }); };
  private readonly onHostVisibilityChange = (): void => {
    if (!document.hidden && this.host.getLive().visible && this.port && this.ready) { this.port.postMessage({ type: "morning-plugin", event: "visibility", value: "visible" }); this.pushTheme(); }
  };

  private readonly onWindowKeyDown = (event: KeyboardEvent): void => {
    const live = this.host.getLive();
    if (!this.active || !this.port || !this.ready || !live.visible || live.zone !== "main") return;
    const findAction = this.state.header?.actions?.find((a) => a.shortcut === "mod+f" && !a.disabled);
    if (!findAction || event.defaultPrevented || event.isComposing || event.altKey || event.shiftKey || event.metaKey === event.ctrlKey || event.key.toLowerCase() !== "f") return;
    event.preventDefault();
    this.port.postMessage({ type: "morning-plugin", event: "ui.action", value: { kind: "action", id: findAction.id } });
  };

  private reportPluginViewLog(text: string): void {
    if (this.instance.target.kind !== "plugin") return;
    const message = text.trim();
    if (!message) return;
    const location = VIEW_LOG_LOCATION_RE.exec(message)?.[1];
    const post = client.POST as unknown as (
      url: "/api/v1/plugins/{name}/logs",
      init: {
        params: { path: { name: string } };
        body: { level: "error"; frame: string; location?: string; message: string };
      },
    ) => Promise<unknown>;
    try {
      void Promise.resolve(
        post("/api/v1/plugins/{name}/logs", {
          params: { path: { name: this.instance.target.name } },
          body: {
            level: "error",
            frame: this.instance.target.entryID,
            ...(location ? { location } : {}),
            message,
          },
        }),
      ).catch(() => {});
    } catch {}
  }

  private buildOpContext(signal?: AbortSignal): BridgeOpContext {
    return {
      owner: this, instance: this.instance, signal,
      viewHeaders: () => buildViewRequestHeaders(this.instance.target, this.host.getLive()),
      live: () => this.host.getLive(),
      getLocation: () => this.host.getLocation(),
      navigate: this.host.navigate,
      openEvidence: this.host.openEvidence,
      takeHostUserActivation: () => this.takeHostUserActivation(),
      startUpload: (src, origin, headers) => this.startUpload(src, origin, headers),
      cancelUpload: (id) => this.cancelUpload(id),
      abortRequest: (id) => {
        const queued = this.queuedRequests.get(id);
        if (queued) {
          this.queuedRequests.delete(id);
          queued.cancel();
          return;
        }
        const c = this.inFlightControllers.get(id);
        if (c) { this.inFlightControllers.delete(id); c.abort(); }
      },
      setHeader: (header) => {
        this.headerReceived = true;
        if (this.headerSettleTimer !== undefined) { window.clearTimeout(this.headerSettleTimer); this.headerSettleTimer = undefined; }
        this.patchState({ header, headerSettled: true });
        const live = this.host.getLive();
        if (live.visible && live.zone === "main") live.options?.onHeaderChange?.(header);
      },
      setSubnavOpen: (open) => { const live = this.host.getLive(); if (live.visible && live.zone === "main") live.options?.onSubnavOpenChange?.(open); },
      setHeight: (height) => { this.patchState({ contentHeight: height }); this.host.getLive().options?.onHeightChange?.(height); },
      setPublishedContext: (publishedContext) => this.patchState({ publishedContext }),
      markReady: () => {
        this.ready = true;
        if (this.handshakeTimer !== undefined) { window.clearTimeout(this.handshakeTimer); this.handshakeTimer = undefined; }
        this.patchState({ status: "ready" });
        if (requiresHeaderSettle(this.instance.target) && !this.headerReceived && this.headerSettleTimer === undefined) {
          this.headerSettleTimer = window.setTimeout(() => { if (this.active) this.patchState({ headerSettled: true }); }, HEADER_SETTLE_TIMEOUT_MS);
        }
        const live = this.host.getLive();
        const initialContext = normalizeContextSnapshot(this.instance.target, live.context);
        this.lastSentContext = initialContext;
        const capabilities = computeViewCapabilities(
          this.instance.target, initialContext, live.allowSuggestions, Boolean(live.options?.onInsertDraft),
          Boolean(live.options?.onInvokeAction), live.zone, live.options?.allowedTableIDs, live.options?.allowTableWrite,
          Boolean(live.options?.onAskAssistant),
        );
        return { type: "morning-plugin", event: "theme", value: collectPluginTheme(), context: initialContext, capabilities };
      },
      appendConsoleLog: (text) => {
        if (this.state.logs.length < 100) this.patchState({ logs: [...this.state.logs, text] });
        this.reportPluginViewLog(text);
      },
      failStartup: (message) => {
        const text = message.trim();
        if (text && this.state.logs.length < 100 && this.state.logs[this.state.logs.length - 1] !== text) {
          this.patchState({ logs: [...this.state.logs, text] });
          this.reportPluginViewLog(text);
        }
        this.failClosed(text ? "" : "ViewCrashedTitle", text);
      },
    };
  }

  private readonly onWindowMessage = (event: MessageEvent): void => {
    const frame = this.host.getIframe();
    if (this.active && event.source === frame?.contentWindow && event.data?.type === "morning-view-inline-fallback" && !this.instance.inlineKit && !this.inlineFallbackTriggered) {
      this.inlineFallbackTriggered = true;
      this.host.onInlineFallback?.();
      return;
    }
    if (!this.active || event.source !== frame?.contentWindow || event.data?.type !== "morning-plugin-connect" || event.ports.length !== 1 || this.port) return;
    const channel = event.ports[0];
    this.port = channel;
    const seen = new Set<string>();
    let inFlight = 0;
    const drain = () => {
      while (this.active && this.port === channel && inFlight < MAX_BRIDGE_CONCURRENT && this.queuedRequests.size > 0) {
        const first = this.queuedRequests.entries().next().value;
        if (!first) break;
        const [nextID, entry] = first;
        this.queuedRequests.delete(nextID);
        inFlight += 1;
        entry.run();
      }
    };

    const handleMessage = async (data: Record<string, unknown>, reqID: string, reply: (v?: unknown, e?: string, m?: ReplyErrorMeta) => void, fastLane: boolean) => {
      let op: MorningViewBridgeOp = "http", payload: Record<string, unknown> = data;
      const controller = fastLane ? undefined : new AbortController();
      if (controller) this.inFlightControllers.set(reqID, controller);
      try {
        ({ op, payload } = normalizeBridgeMessage(data));
        reply(await OP_HANDLERS[op](payload, this.buildOpContext(controller?.signal)));
      } catch (e) {
        this.handleOpError(e, op, payload, reply);
      } finally {
        if (controller) this.inFlightControllers.delete(reqID);
        if (!fastLane) { inFlight -= 1; drain(); }
      }
    };

    channel.onmessage = ({ data }) => {
      if (!this.active || this.port !== channel || !data || typeof data !== "object") return;
      if ((data as Record<string, unknown>).type === "morning-plugin" && (data as Record<string, unknown>).event === "ui.typing") {
        const nextTyping = Boolean((data as Record<string, unknown>).value);
        if (this.state.userTyping !== nextTyping) this.patchState({ userTyping: nextTyping });
        return;
      }
      if (typeof data.id !== "string") return;
      if ((data as Record<string, unknown>).type === "morning-plugin" && this.pendingDraftAcks.has(data.id)) {
        const ack = this.pendingDraftAcks.get(data.id)!;
        this.pendingDraftAcks.delete(data.id);
        window.clearTimeout(ack.timer);
        const val = (data as Record<string, unknown>).value;
        ack.resolve(isPlainObject(val) && val.inserted === true);
        return;
      }
      if (data.id.length > 32 || seen.has(data.id)) return;
      const reply = (value?: unknown, errText?: string, meta?: ReplyErrorMeta) => {
        if (!this.active || channel !== this.port) return;
        if (!errText && isTransferableEnvelope(value)) {
          channel.postMessage({ type: "morning-plugin", id: data.id, transfer: "json-envelope", buffer: value.buffer, ...(value.wrapData ? { wrapData: true } : {}), ...(value.source ? { source: value.source } : {}), ...(value.unwrapOutput ? { unwrapOutput: true } : {}) }, [value.buffer]);
          return;
        }
        channel.postMessage({ type: "morning-plugin", id: data.id, value, error: errText, ...(meta?.status !== undefined ? { status: meta.status } : {}), ...(meta?.code !== undefined ? { code: meta.code } : {}), ...(meta?.data !== undefined ? { data: meta.data } : {}), ...(meta?.current !== undefined ? { current: meta.current } : {}) });
      };
      const isFast = isFastLaneMessage(data as Record<string, unknown>);
      if (!isFast && inFlight >= MAX_BRIDGE_CONCURRENT && this.queuedRequests.size >= MAX_QUEUED_OPS) { reply(undefined, "Too many queued view operations."); return; }
      seen.add(data.id);
      if (seen.size > MAX_SEEN_IDS) { const oldest = seen.values().next().value; if (oldest !== undefined) seen.delete(oldest); }
      if (isFast) { void handleMessage(data as Record<string, unknown>, data.id, reply, true); return; }
      this.queuedRequests.set(data.id, {
        run: () => { void handleMessage(data as Record<string, unknown>, data.id, reply, false); },
        cancel: () => { reply(undefined, "Aborted", { code: "aborted" }); },
      });
      drain();
    };
    channel.start();
  };

  private handleOpError(err: unknown, op: MorningViewBridgeOp, payload: Record<string, unknown>, reply: (v?: unknown, e?: string, m?: ReplyErrorMeta) => void): void {
    if (err instanceof ApiError) {
      const code = err.code || undefined;
      const policy = resolveErrorPolicy(op, payload, this.instance.target.kind);
      if (err.status === 409) {
        if (policy.on409StaleUpdate) this.patchState({ staleUpdate: true });
        reply(undefined, errorMessage(err), { status: 409, code: code ?? "conflict", data: err.data, current: err.data });
      } else if (err.status === 401) {
        if (policy.on401UpstreamPassthrough && isChannelUpstreamAuthErrorData(err.data)) {
          reply(undefined, errorMessage(err), { status: 401, code: err.data.errorCode, data: err.data });
        } else {
          reply(undefined, errorMessage(err), { status: 401, code, data: err.data });
          this.failClosed("", errorMessage(err));
        }
      } else if (err.status === 404 && policy.on404WithoutDataFailClosed && !isPlainObject(err.data)) {
        reply(undefined, errorMessage(err), { status: 404, code, data: err.data });
        this.failClosed("", errorMessage(err));
      } else {
        reply(undefined, errorMessage(err), { status: err.status, code, data: err.data });
      }
    } else if (err instanceof BridgeCodeError) {
      reply(undefined, err.message, { code: err.code, ...(err.status !== undefined ? { status: err.status } : {}) });
    } else {
      reply(undefined, errorMessage(err));
    }
  }
}
