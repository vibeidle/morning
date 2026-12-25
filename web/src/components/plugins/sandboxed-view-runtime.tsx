import { AlertTriangle, Copy, RotateCw, Trash2 } from "lucide-react";
import { useEffect, useLayoutEffect, useMemo, useRef, useSyncExternalStore, type MutableRefObject, type ReactNode } from "react";
import { toast } from "sonner";
import { MorningViewIframe, ViewErrorBoundary, ViewErrorCard, ViewLoadingOverlay } from "@/components/plugins/morning-view-iframe";
import { buildViewPoolKey, usePluginViewPool, type PoolController, type PoolRect } from "@/components/plugins/plugin-view-pool";
import { HEADER_ICON_MAP } from "@/components/plugins/view-header-icons";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/display";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { useSession } from "@/lib/auth";
import { copyTextToClipboard } from "@/lib/clipboard";
import {
  DEFAULT_HANDSHAKE_TIMEOUT_MS, DEFAULT_IDLE_TIMEOUT_MS, useStatelessView,
  type InvokePluginActionRequest, type PluginViewContext, type PublishedViewContext, type ViewHeaderAction,
  type ViewHeaderActionEvent, type ViewHeaderBadge, type ViewHeaderSpec, type ViewPoolZone, type ViewRouteHost,
  type ViewRuntimeStatus, type ViewTarget,
} from "@/lib/plugin-session";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { pt } from "@/locales/plugins";
import { shared } from "@/locales/shared";

export interface ViewRuntimeState {
  status: ViewRuntimeStatus;
  logs: string[];
  clearLogs: () => void;
  hasUpdate: boolean;
}

/** Delivers a one-shot action event once a mounted plugin view reaches ready. */
export function useViewActionDelivery({
  actionID, viewStatus, entryKey, channelID, sessionID, messageID, actionRef,
}: {
  actionID?: string;
  viewStatus: ViewRuntimeStatus;
  entryKey: string;
  channelID?: string;
  sessionID?: string;
  messageID?: string;
  actionRef: MutableRefObject<((event: ViewHeaderActionEvent) => void) | null>;
}) {
  const deliveredRef = useRef<string | null>(null);
  useEffect(() => {
    if (!actionID || viewStatus !== "ready" || !actionRef.current) return;
    const sig = `${entryKey}|${actionID}|${channelID ?? ""}|${sessionID ?? ""}|${messageID ?? ""}`;
    if (deliveredRef.current === sig) return;
    deliveredRef.current = sig;
    actionRef.current({ kind: "action", id: actionID, ...(channelID ? { channelID } : {}), ...(sessionID ? { sessionID } : {}), ...(messageID ? { messageID } : {}) });
  }, [actionID, viewStatus, entryKey, channelID, sessionID, messageID, actionRef]);
}

export interface SandboxedViewRuntimeProps {
  target: ViewTarget | null;
  iframeTitle: string;
  hostLabel?: string;
  context: PluginViewContext;
  zone?: ViewPoolZone;
  routeHost?: ViewRouteHost;
  ownPageIDs?: readonly string[];
  idleTimeoutMs?: number;
  handshakeTimeoutMs?: number;
  pinned?: boolean;
  reloadToken?: number;
  externalError?: string;
  onReloadRequest?: () => void;
  onStateChange?: (state: ViewRuntimeState) => void;
  onHeaderChange?: (header: ViewHeaderSpec | null) => void;
  onSubnavOpenChange?: (open: boolean) => void;
  onInsertDraft?: (text: string, opts?: { channelID?: string; sessionID?: string }) => boolean | void | Promise<boolean | void>;
  onInvokeAction?: (invocation: InvokePluginActionRequest) => void | Promise<void>;
  actionRef?: MutableRefObject<((event: ViewHeaderActionEvent) => void) | null>;
  insertDraftRef?: MutableRefObject<((text: string) => Promise<boolean>) | null>;
  poolScopeKey?: string;
  allowedTableIDs?: readonly string[];
  allowTableWrite?: boolean;
  onOpenRecord?: (rowID: string, tableID: string) => void;
}

export function ViewDiagnosticsPopover({ logs, onClear }: { logs: string[]; onClear?: () => void }) {
  if (logs.length === 0) return null;
  const label = formatMessage(pt("ConsoleErrors"), { count: logs.length });
  const text = logs.join("\n");
  const handleCopy = async () => {
    try { await copyTextToClipboard(text); toast.success(liveCopy(() => shared.copied)); }
    catch { toast.error(liveCopy(() => shared.copyFailed)); }
  };
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button type="button" variant="ghost" size="icon-sm" className="app-no-drag text-warning" aria-label={label} title={label}>
          <AlertTriangle className="size-4" aria-hidden />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="grid max-h-[min(28rem,calc(100dvh-6rem))] w-[min(28rem,calc(100vw-2rem))] gap-2 text-xs">
        <div className="flex items-center justify-between gap-2">
          <span className="font-semibold text-foreground">{label}</span>
          <div className="flex items-center gap-1">
            <Button type="button" variant="ghost" size="sm" className="h-6 px-2 text-xs" onClick={() => void handleCopy()}>
              <Copy className="size-3" aria-hidden />{shared.copy}
            </Button>
            {onClear && (
              <Button type="button" variant="ghost" size="sm" className="h-6 px-2 text-xs" onClick={onClear}>
                <Trash2 className="size-3" aria-hidden />{pt("Clear")}
              </Button>
            )}
          </div>
        </div>
        <pre className="max-h-72 overflow-auto rounded-control bg-muted p-2.5 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-words text-foreground">{text}</pre>
      </PopoverContent>
    </Popover>
  );
}

export interface ViewShellHeaderStatusProps {
  badges: readonly ViewHeaderBadge[];
  inlineActions: readonly ViewHeaderAction[];
  hasUpdate: boolean;
  onReload: () => void;
  onAction: (event: ViewHeaderActionEvent) => void;
  logs: string[];
  onClearLogs: () => void;
  showDiagnostics: boolean;
  leading?: ReactNode;
  trailing?: ReactNode;
  gapClassName?: string;
}

export function ViewShellHeaderStatus({
  badges, inlineActions, hasUpdate, onReload, onAction, logs, onClearLogs, showDiagnostics, leading, trailing, gapClassName = "gap-1.5",
}: ViewShellHeaderStatusProps) {
  return (
    <span className={cn("inline-flex items-center whitespace-nowrap", gapClassName)}>
      {leading}
      {badges.map((b, i) => {
        const Icon = b.icon ? HEADER_ICON_MAP[b.icon] : undefined;
        return <Badge key={`${b.label}-${i}`} tone={b.tone}>{Icon && <Icon className="size-3" aria-hidden />}{b.label}</Badge>;
      })}
      {hasUpdate && (
        <>
          <Badge tone="primary">{pt("ViewUpdateAvailable")}</Badge>
          <Button type="button" variant="outline" size="sm" className="h-7 gap-1 px-2 text-xs whitespace-nowrap" onClick={onReload}>
            <RotateCw className="size-3" aria-hidden />{pt("Reload")}
          </Button>
        </>
      )}
      {inlineActions.map((a) => {
        const Icon = HEADER_ICON_MAP[a.icon];
        return (
          <Button key={a.id} type="button" variant={a.pressed ? "secondary" : "ghost"} size="icon-sm" aria-pressed={a.pressed} aria-label={a.label} title={a.label} disabled={a.disabled} onClick={() => onAction({ kind: "action", id: a.id })} className="app-no-drag">
            <Icon className="size-4" aria-hidden />
          </Button>
        );
      })}
      {showDiagnostics && <ViewDiagnosticsPopover logs={logs} onClear={onClearLogs} />}
      {trailing}
    </span>
  );
}

export function HostSuggestionStrip({ context, onSelect }: { context: PublishedViewContext | null; onSelect: (text: string) => void }) {
  if (!context || (!context.summary && context.suggestions.length === 0)) return null;
  return (
    <div role="region" aria-label={pt("Suggestions")} className="flex shrink-0 flex-wrap items-center gap-2 border-t bg-muted/40 px-4 py-2 text-xs">
      <span className="shrink-0 font-medium text-muted-foreground whitespace-nowrap">{pt("Suggestions")}</span>
      {context.summary && <span className="min-w-0 truncate text-muted-foreground">{context.summary}</span>}
      {context.suggestions.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5">
          {context.suggestions.map((item, i) => (
            <Button key={`${item.label}-${i}`} type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs whitespace-nowrap" aria-label={formatMessage(pt("InsertSuggestion"), { label: item.label })} onClick={() => onSelect(item.text)}>
              {item.label}
            </Button>
          ))}
        </div>
      )}
    </div>
  );
}

const measureRect = (el: HTMLElement | null): PoolRect | null => {
  if (!el) return null;
  const r = el.getBoundingClientRect();
  return { top: Math.round(r.top), left: Math.round(r.left), width: Math.round(r.width), height: Math.round(r.height) };
};
const noopClear = () => {};
const noopDraft = () => Promise.resolve(false);
const noopSubscribe = () => () => {};
const getUndef = () => undefined;

function usePooledBinding(pool: PoolController | null, props: SandboxedViewRuntimeProps, slotRef: React.RefObject<HTMLDivElement | null>) {
  const active = Boolean(pool && props.target && !props.externalError);
  const poolKey = active && props.target ? buildViewPoolKey(props.target, props.poolScopeKey) : "";
  const zone = props.zone ?? "main";
  const handshakeTimeoutMs = props.handshakeTimeoutMs ?? DEFAULT_HANDSHAKE_TIMEOUT_MS;
  const idleTimeoutMs = props.idleTimeoutMs ?? DEFAULT_IDLE_TIMEOUT_MS;
  const pinned = props.pinned ?? false;
  const latestRef = useRef(props);
  latestRef.current = props;

  const snapshot = useSyncExternalStore(
    active && pool ? pool.subscribe : noopSubscribe,
    () => (active && pool ? pool.getSnapshot(poolKey) : undefined),
    getUndef,
  );

  useLayoutEffect(() => {
    if (active && zone === "main") props.onHeaderChange?.(snapshot?.header ?? null);
  }, [active, poolKey, zone, snapshot?.header, props.onHeaderChange]);

  useLayoutEffect(() => {
    if (!active || !pool) return;
    const p = latestRef.current;
    pool.activate({
      key: poolKey, zone, routeHost: p.routeHost, target: p.target!, iframeTitle: p.iframeTitle, hostLabel: p.hostLabel,
      context: p.context, handshakeTimeoutMs, idleTimeoutMs, pinned: p.pinned ?? false, rect: measureRect(slotRef.current),
      allowedTableIDs: p.allowedTableIDs, allowTableWrite: p.allowTableWrite, onOpenRecord: p.onOpenRecord,
      onSubnavOpenChange: p.onSubnavOpenChange, onInsertDraft: p.onInsertDraft, onInvokeAction: p.onInvokeAction,
    });
    return () => pool.deactivate(poolKey);
  }, [active, pool, poolKey, zone, handshakeTimeoutMs, idleTimeoutMs]);

  useEffect(() => {
    if (!active || !pool || !props.target) return;
    pool.sync(poolKey, {
      target: props.target, context: props.context, routeHost: props.routeHost, pinned,
      allowedTableIDs: props.allowedTableIDs, allowTableWrite: props.allowTableWrite,
      onOpenRecord: props.onOpenRecord, onSubnavOpenChange: props.onSubnavOpenChange,
      onInsertDraft: props.onInsertDraft, onInvokeAction: props.onInvokeAction,
    });
  }, [active, pool, poolKey, props.target, props.context, props.routeHost, pinned, props.allowedTableIDs, props.allowTableWrite, props.onOpenRecord, props.onSubnavOpenChange, props.onInsertDraft, props.onInvokeAction]);

  const logsLen = snapshot?.logs.length ?? 0;
  useEffect(() => {
    if (!active || !pool) return;
    const el = slotRef.current;
    if (!el) return;
    const sync = () => pool.updateRect(poolKey, measureRect(el));
    sync();
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(sync) : undefined;
    ro?.observe(el);
    window.addEventListener("resize", sync);
    window.addEventListener("scroll", sync, true);
    return () => { ro?.disconnect(); window.removeEventListener("resize", sync); window.removeEventListener("scroll", sync, true); };
  }, [active, pool, poolKey, slotRef, logsLen, snapshot?.publishedContext]);

  return { active, poolKey, snapshot };
}

/**
 * SandboxedViewRuntime hosts a stateless 3-state (`loading | ready | error`) sandboxed view,
 * backed by the external-store keep-alive pool when inside `PluginViewPoolProvider` and falling
 * back seamlessly to standalone mode otherwise through a single unified state surface.
 */
export function SandboxedViewRuntime(props: SandboxedViewRuntimeProps) {
  const { isAdmin } = useSession();
  const pool = usePluginViewPool();
  const slotRef = useRef<HTMLDivElement>(null);
  const prevReloadRef = useRef(props.reloadToken ?? 0);

  const pooled = usePooledBinding(pool, props, slotRef);
  const standalone = useStatelessView(pooled.active || props.externalError ? null : props.target, {
    context: props.context, visible: true, zone: props.zone ?? "main", routeHost: props.routeHost,
    ownPageIDs: props.ownPageIDs, handshakeTimeoutMs: props.handshakeTimeoutMs ?? DEFAULT_HANDSHAKE_TIMEOUT_MS,
    allowSuggestions: isAdmin, hostLabel: props.hostLabel, allowedTableIDs: props.allowedTableIDs,
    allowTableWrite: props.allowTableWrite, onOpenRecord: props.onOpenRecord,
    onHeaderChange: pooled.active ? undefined : props.onHeaderChange,
    onSubnavOpenChange: props.onSubnavOpenChange, onInsertDraft: props.onInsertDraft, onInvokeAction: props.onInvokeAction,
  });

  useEffect(() => {
    const token = props.reloadToken ?? 0;
    if (prevReloadRef.current === token) return;
    prevReloadRef.current = token;
    if (pooled.active && pool && props.target) pool.reload(pooled.poolKey, props.target);
    else standalone.reload();
  }, [props.reloadToken, props.target, pooled.active, pooled.poolKey, pool, standalone]);

  const status: ViewRuntimeStatus = pooled.active
    ? (pooled.snapshot?.status ?? "loading")
    : props.externalError ? "error" : props.target ? standalone.status : "loading";
  const error = pooled.active ? (pooled.snapshot?.error ?? "") : (props.externalError || standalone.error);
  const logs = useMemo(() => (pooled.active ? (pooled.snapshot?.logs ?? []) : standalone.logs), [pooled.active, pooled.snapshot?.logs, standalone.logs]);
  const clearLogs = pooled.active ? (pooled.snapshot?.clearLogs ?? noopClear) : standalone.clearLogs;
  const hasUpdate = pooled.active ? (pooled.snapshot?.hasUpdate ?? false) : standalone.hasUpdate;
  const publishedContext = pooled.active ? (pooled.snapshot?.publishedContext ?? null) : standalone.publishedContext;
  const insertDraft = pooled.active ? (pooled.snapshot?.insertDraft ?? noopDraft) : standalone.insertDraft;
  const dispatchAction = pooled.active ? (pooled.snapshot?.dispatchAction ?? null) : standalone.dispatchAction;

  useEffect(() => { props.onStateChange?.({ status, logs, clearLogs, hasUpdate }); }, [status, logs, clearLogs, hasUpdate, props.onStateChange]);
  useLayoutEffect(() => {
    if (!props.actionRef) return;
    props.actionRef.current = dispatchAction;
    return () => { props.actionRef!.current = null; };
  }, [props.actionRef, dispatchAction]);
  useLayoutEffect(() => {
    if (!props.insertDraftRef) return;
    props.insertDraftRef.current = pooled.active ? (pooled.snapshot?.insertDraft ?? null) : standalone.insertDraft;
    return () => { props.insertDraftRef!.current = null; };
  }, [props.insertDraftRef, pooled.active, pooled.snapshot?.insertDraft, standalone.insertDraft]);

  const handleReload = () => {
    props.onReloadRequest?.();
    if (pooled.active && pool && props.target) pool.reload(pooled.poolKey, props.target);
    else standalone.reload();
  };

  return (
    <ViewErrorBoundary fallbackTitle={props.iframeTitle} compact={false} onRetry={handleReload}>
      <div className="relative flex h-full min-h-0 flex-1 flex-col">
        <div ref={slotRef} data-plugin-slot={pooled.active ? props.context.slot : undefined} data-view-status={status} className="relative flex min-h-80 w-full flex-1 flex-col">
          {status === "loading" && <ViewLoadingOverlay />}
          {status === "error" && <ViewErrorCard error={error} onReload={handleReload} />}
          {!pooled.active && standalone.documentUrl && status !== "error" && (
            <MorningViewIframe
              frameKey={standalone.frameKey} iframeRef={standalone.iframe} title={props.iframeTitle}
              src={standalone.documentUrl}
              capabilities={props.target?.kind === "channel" ? props.target.capabilities : undefined}
              onLoad={standalone.onLoad}
              className={cn("min-h-80 w-full flex-1 border-0 bg-background transition-opacity duration-150", standalone.visualReady ? "opacity-100" : "opacity-0")}
            />
          )}
        </div>
        {isAdmin && status === "ready" && <HostSuggestionStrip context={publishedContext} onSelect={(text) => { void insertDraft(text); }} />}
      </div>
    </ViewErrorBoundary>
  );
}
