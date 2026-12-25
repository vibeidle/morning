import { AlertCircle, MoreHorizontal, RotateCw } from "lucide-react";
import { Component, useCallback, useEffect, useRef, useState, type CSSProperties, type ReactNode, type Ref } from "react";
import { PluginIcon, type PluginIconSpec } from "@/components/plugins/plugin-icon";
import { Button } from "@/components/ui/button";
import { Badge, Skeleton } from "@/components/ui/display";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/menu";
import {
  buildViewDocumentUrl,
  currentHostColorScheme,
  DEFAULT_HANDSHAKE_TIMEOUT_MS,
  extractPluginStylesFromHTML,
  isIgnoredPluginConsoleError,
  normalizeInlinePanelHeight,
  useStatelessView,
  type PluginViewContext,
  type ViewTarget,
} from "@/lib/plugin-session";
import { cn } from "@/lib/utils";
import { pt } from "@/locales/plugins";
import { wt } from "@/locales/workspace";

export type ViewFrameCapability = "media" | "pointerLock" | "fullscreen" | "clipboard";

const CAPABILITY_ALLOW_TOKENS: Record<ViewFrameCapability, string> = {
  media: "camera; microphone",
  pointerLock: "pointer-lock",
  fullscreen: "fullscreen",
  clipboard: "clipboard-read; clipboard-write",
};

/** Maps generic Morning view capabilities to an iframe `allow` Permissions Policy attribute. */
export function buildIframeAllowAttr(capabilities?: readonly ViewFrameCapability[]): string | undefined {
  if (!capabilities?.length) return undefined;
  const tokens: string[] = [];
  for (const cap of capabilities) {
    const token = CAPABILITY_ALLOW_TOKENS[cap];
    if (token && !tokens.includes(token)) tokens.push(token);
  }
  return tokens.length > 0 ? tokens.join("; ") : undefined;
}

export function ViewLoadingOverlay({ compact = false }: { compact?: boolean }) {
  return (
    <div role="status" className={cn("absolute inset-0 grid place-items-center", compact ? "z-10 bg-card p-3" : "z-20 bg-background p-6")}>
      <div className={cn("grid w-full", compact ? "gap-2" : "max-w-md gap-3")}>
        <Skeleton className={compact ? "h-4 w-32" : "h-5 w-40"} />
        <Skeleton className={compact ? "h-16 w-full" : "h-28 w-full"} />
        <span className="sr-only">{wt("Loading")}</span>
      </div>
    </div>
  );
}

export function ViewErrorCard({
  error,
  onReload,
  onSwitchToDefaultView,
  compact = false,
}: {
  error: string;
  onReload: () => void;
  onSwitchToDefaultView?: () => void;
  compact?: boolean;
}) {
  const content = (
    <div className={cn("grid gap-2", compact ? "rounded-control border bg-muted/20 p-3 text-xs" : "w-full max-w-md gap-3 rounded-card border bg-card p-5 text-sm")}>
      <div role="alert" className="flex items-start gap-2">
        <AlertCircle aria-hidden className={cn("mt-0.5 shrink-0 text-destructive", compact ? "size-3.5" : "size-4")} />
        <p className="font-medium text-foreground">{error || pt("ViewCrashedTitle")}</p>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Button type="button" variant="outline" size="sm" className={compact ? "h-7 px-2 text-xs" : undefined} onClick={onReload}>
          <RotateCw className={compact ? "size-3" : undefined} aria-hidden />
          {pt("Reopen")}
        </Button>
        {onSwitchToDefaultView && (
          <Button type="button" variant="ghost" size="sm" className={compact ? "h-7 px-2 text-xs" : undefined} onClick={onSwitchToDefaultView}>
            {pt("SwitchToDefaultView")}
          </Button>
        )}
      </div>
    </div>
  );
  return compact ? content : <div className="grid h-full place-items-center p-6">{content}</div>;
}

/** Single-view Error Boundary isolating crashes per view/card and ignoring WebKit ResizeObserver loop noise. */
export class ViewErrorBoundary extends Component<
  { fallbackTitle?: string; compact?: boolean; onRetry?: () => void; onSwitchToDefaultView?: () => void; children: ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null };

  static getDerivedStateFromError(error: Error): { error: Error | null } {
    return error && isIgnoredPluginConsoleError(error.message) ? { error: null } : { error };
  }

  private readonly handleRetry = () => {
    this.setState({ error: null });
    this.props.onRetry?.();
  };

  render() {
    if (this.state.error) {
      const label = this.props.fallbackTitle ? `${this.props.fallbackTitle} — ${pt("ViewCrashedTitle")}` : pt("ViewCrashedTitle");
      return <ViewErrorCard error={label} compact={this.props.compact ?? true} onReload={this.handleRetry} onSwitchToDefaultView={this.props.onSwitchToDefaultView} />;
    }
    return this.props.children;
  }
}

export { ViewErrorBoundary as PanelErrorBoundary };

export interface MorningViewIframeProps {
  frameKey: string;
  iframeRef?: Ref<HTMLIFrameElement>;
  title: string;
  src: string;
  capabilities?: readonly ViewFrameCapability[];
  onLoad?: () => void;
  className?: string;
  style?: CSSProperties;
  hasUpdate?: boolean;
  onReload?: () => void;
  onSwitchToDefaultView?: () => void;
  showControls?: boolean;
  compactError?: boolean;
}

/** Repository-wide single sandboxed view <iframe> host (opaque origin, capability allow, Error Boundary, escape menu). */
export function MorningViewIframe({
  frameKey, iframeRef, title, src, capabilities, onLoad, className, style,
  hasUpdate, onReload, onSwitchToDefaultView, showControls = false, compactError = false,
}: MorningViewIframeProps) {
  const allow = buildIframeAllowAttr(capabilities);
  const showFloating = showControls && (hasUpdate || onReload || onSwitchToDefaultView);
  return (
    <ViewErrorBoundary fallbackTitle={title} compact={compactError} onRetry={onReload} onSwitchToDefaultView={onSwitchToDefaultView}>
      {showFloating && (
        <div className="absolute top-1.5 right-1.5 z-20 flex items-center gap-1">
          {hasUpdate && onReload && (
            <Badge tone="primary" className="gap-1">
              <span>{pt("ViewUpdateAvailable")}</span>
              <button type="button" onClick={onReload} className="underline hover:no-underline">{pt("Reload")}</button>
            </Badge>
          )}
          {(onReload || onSwitchToDefaultView) && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button type="button" variant="ghost" size="icon-sm" aria-label={pt("ViewMenuLabel")} className="size-6 bg-background/80 backdrop-blur-xs">
                  <MoreHorizontal className="size-3.5" aria-hidden />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {onReload && (
                  <DropdownMenuItem onSelect={onReload}>
                    <RotateCw className="size-3.5" aria-hidden />
                    <span>{pt("ReloadView")}</span>
                  </DropdownMenuItem>
                )}
                {onSwitchToDefaultView && <DropdownMenuItem onSelect={onSwitchToDefaultView}><span>{pt("SwitchToDefaultView")}</span></DropdownMenuItem>}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
      )}
      <iframe key={frameKey} ref={iframeRef} title={title} src={src} sandbox="allow-scripts" referrerPolicy="no-referrer" allow={allow} onLoad={onLoad} className={className} style={style} />
    </ViewErrorBoundary>
  );
}

export interface InlinePluginFrameProps {
  target: ViewTarget;
  title: string;
  iframeTitle?: string;
  context: PluginViewContext;
  ownPageIDs?: readonly string[];
  allowedTableIDs?: readonly string[];
  allowTableWrite?: boolean;
  onOpenRecord?: (rowID: string, tableID: string) => void;
  handshakeTimeoutMs?: number;
  defaultHeight?: number;
  growMode?: "height" | "minHeight";
  capabilities?: readonly ViewFrameCapability[];
  containerDataAttr?: Record<string, string>;
  containerClassName?: string;
  iframeClassName?: string;
}

/** Unified in-flow auto-height host shared across all inline slots without a 2400px height cap. */
export function InlinePluginFrame({
  target, title, iframeTitle, context, ownPageIDs, allowedTableIDs, allowTableWrite,
  onOpenRecord, handshakeTimeoutMs = DEFAULT_HANDSHAKE_TIMEOUT_MS, defaultHeight = 160,
  growMode = "height", capabilities, containerDataAttr, containerClassName, iframeClassName,
}: InlinePluginFrameProps) {
  const { documentUrl, frameKey, status, error, hasUpdate, contentHeight, iframe, reload, onLoad } = useStatelessView(target, {
    context, visible: true, zone: "inline", handshakeTimeoutMs, allowSuggestions: false,
    hostLabel: title, ownPageIDs, allowedTableIDs, allowTableWrite, onOpenRecord,
  });
  const height = contentHeight !== null ? normalizeInlinePanelHeight(contentHeight) : defaultHeight;
  if (status === "error") return <ViewErrorCard error={error || pt("ViewErrorTitle")} onReload={reload} compact />;
  return (
    <div
      {...containerDataAttr}
      data-view-status={status}
      className={cn("relative w-full", containerClassName)}
      style={{ overflow: "clip", ...(growMode === "minHeight" ? { minHeight: `${height}px` } : { height: `${height}px` }) }}
    >
      {status === "loading" && <ViewLoadingOverlay compact />}
      {documentUrl && (
        <MorningViewIframe
          frameKey={frameKey} iframeRef={iframe} title={iframeTitle ?? title} src={documentUrl}
          capabilities={capabilities} onLoad={onLoad} hasUpdate={hasUpdate} onReload={reload}
          showControls={hasUpdate} compactError
          className={cn("block w-full border-0 bg-background", iframeClassName)}
          style={{ height: `${height}px` }}
        />
      )}
    </div>
  );
}

export interface ShadowPluginViewFrameProps {
  target: Extract<ViewTarget, { kind: "plugin" }>;
  title: string;
  context: PluginViewContext;
  ownPageIDs?: readonly string[];
  autoSwap?: boolean;
  cssOnlyUpdate?: boolean;
  viewError?: string;
  handshakeTimeoutMs?: number;
  onLogsChange?: (logs: string[]) => void;
  onStatusChange?: (status: "loading" | "ready" | "error") => void;
  className?: string;
}

function ShadowSlotFrame({
  slotId,
  target,
  title,
  context,
  ownPageIDs,
  visible,
  handshakeTimeoutMs,
  onReady,
  onError,
  onLogsChange,
  onUserTypingChange,
  updateCSSRef,
}: {
  slotId: number;
  target: Extract<ViewTarget, { kind: "plugin" }>;
  title: string;
  context: PluginViewContext;
  ownPageIDs?: readonly string[];
  visible: boolean;
  handshakeTimeoutMs: number;
  onReady?: (slotId: number, target: Extract<ViewTarget, { kind: "plugin" }>) => void;
  onError?: (slotId: number, err: string) => void;
  onLogsChange?: (logs: string[]) => void;
  onUserTypingChange?: (typing: boolean) => void;
  updateCSSRef?: { current: ((css: string) => boolean) | null };
}) {
  const view = useStatelessView(target, {
    context,
    visible,
    zone: "aside",
    handshakeTimeoutMs,
    allowSuggestions: false,
    hostLabel: title,
    ownPageIDs,
  });

  useEffect(() => {
    if (updateCSSRef) updateCSSRef.current = view.updateCSS;
    return () => {
      if (updateCSSRef && updateCSSRef.current === view.updateCSS) updateCSSRef.current = null;
    };
  }, [updateCSSRef, view.updateCSS]);

  useEffect(() => {
    if (view.status === "ready") onReady?.(slotId, target);
    else if (view.status === "error") onError?.(slotId, view.error || pt("ViewCrashedTitle"));
  }, [view.status, view.error, onReady, onError, slotId, target]);

  useEffect(() => {
    onLogsChange?.(view.recentErrors);
  }, [view.recentErrors, onLogsChange]);

  useEffect(() => {
    onUserTypingChange?.(view.userTyping);
  }, [view.userTyping, onUserTypingChange]);

  if (!view.documentUrl) return null;
  return (
    <MorningViewIframe
      frameKey={view.frameKey}
      iframeRef={view.iframe}
      title={title}
      src={view.documentUrl}
      onLoad={view.onLoad}
      className="h-full w-full border-0 bg-background"
    />
  );
}

/**
 * ShadowPluginViewFrame renders a live plugin view with background shadow-iframe preloading and
 * atomic promotion on ready: pure CSS edits update in-place (<3ms), active user typing defers
 * swap behind a non-intrusive badge, and failed/timed-out shadow loads preserve the last good frame.
 */
export function ShadowPluginViewFrame({
  target,
  title,
  context,
  ownPageIDs,
  autoSwap = true,
  cssOnlyUpdate = false,
  viewError = "",
  handshakeTimeoutMs = DEFAULT_HANDSHAKE_TIMEOUT_MS,
  onLogsChange,
  onStatusChange,
  className,
}: ShadowPluginViewFrameProps) {
  type SlotState = { id: number; target: Extract<ViewTarget, { kind: "plugin" }> };
  const seqRef = useRef(1);
  const [slots, setSlots] = useState<SlotState[]>(() => [{ id: 1, target }]);
  const [activeSlotId, setActiveSlotId] = useState(1);
  const [shadowSlotId, setShadowSlotId] = useState<number | null>(null);
  const [activeStatus, setActiveStatus] = useState<"loading" | "ready" | "error">("loading");
  const [activeError, setActiveError] = useState("");
  const [shadowError, setShadowError] = useState("");
  const [deferredTarget, setDeferredTarget] = useState<Extract<ViewTarget, { kind: "plugin" }> | null>(null);
  const userTypingRef = useRef(false);
  const updateCSSRef = useRef<((css: string) => boolean) | null>(null);
  const latestTargetRef = useRef(target);
  latestTargetRef.current = target;
  const appliedShaRef = useRef(target.sha);
  const cssFetchKeyRef = useRef<string | null>(null);
  const activeSlotIdRef = useRef(activeSlotId);
  activeSlotIdRef.current = activeSlotId;
  const shadowSlotIdRef = useRef(shadowSlotId);
  shadowSlotIdRef.current = shadowSlotId;

  const activeSlot = slots.find((slot) => slot.id === activeSlotId) ?? slots[0];
  const targetName = target.name;
  const targetEntryID = target.entryID;
  const targetSha = target.sha;
  const targetReference = target.reference ?? "";
  const sameIdentity = activeSlot.target.name === targetName && activeSlot.target.entryID === targetEntryID;
  if (!sameIdentity) {
    const nextID = ++seqRef.current;
    setSlots([{ id: nextID, target }]);
    setActiveSlotId(nextID);
    setShadowSlotId(null);
    setActiveStatus("loading");
    setActiveError("");
    setShadowError("");
    setDeferredTarget(null);
    appliedShaRef.current = targetSha;
    cssFetchKeyRef.current = null;
  }

  const startShadowLoad = useCallback((nextTarget: Extract<ViewTarget, { kind: "plugin" }>) => {
    const nextID = ++seqRef.current;
    appliedShaRef.current = nextTarget.sha;
    cssFetchKeyRef.current = null;
    setShadowError("");
    setDeferredTarget(null);
    setSlots((prev) => {
      const keepActive = prev.find((slot) => slot.id === activeSlotIdRef.current) ?? prev[0];
      return keepActive ? [keepActive, { id: nextID, target: nextTarget }] : [{ id: nextID, target: nextTarget }];
    });
    setShadowSlotId(nextID);
  }, []);

  useEffect(() => {
    if (!sameIdentity || !targetSha || targetSha === appliedShaRef.current) return;
    const desiredTarget = latestTargetRef.current;
    if (!autoSwap) {
      appliedShaRef.current = targetSha;
      setDeferredTarget(desiredTarget);
      return;
    }
    if (cssOnlyUpdate && activeStatus === "ready" && updateCSSRef.current) {
      const fetchKey = `${targetName}\0${targetEntryID}\0${targetReference}\0${targetSha}`;
      if (cssFetchKeyRef.current === fetchKey) return;
      cssFetchKeyRef.current = fetchKey;
      const url = buildViewDocumentUrl(desiredTarget, targetSha, currentHostColorScheme());
      void fetch(url, { credentials: "same-origin" })
        .then((res) => (res.ok ? res.text() : Promise.reject(new Error(`HTTP ${res.status}`))))
        .then((html) => {
          if (cssFetchKeyRef.current !== fetchKey) return;
          cssFetchKeyRef.current = null;
          const current = latestTargetRef.current;
          if (current.name !== targetName || current.entryID !== targetEntryID || current.sha !== targetSha) return;
          const css = extractPluginStylesFromHTML(html);
          if (updateCSSRef.current?.(css)) {
            appliedShaRef.current = targetSha;
            setShadowError("");
            return;
          }
          startShadowLoad(current);
        })
        .catch(() => {
          if (cssFetchKeyRef.current !== fetchKey) return;
          cssFetchKeyRef.current = null;
          const current = latestTargetRef.current;
          if (current.name === targetName && current.entryID === targetEntryID && current.sha === targetSha) {
            startShadowLoad(current);
          }
        });
      return;
    }
    if (userTypingRef.current) {
      appliedShaRef.current = targetSha;
      setDeferredTarget(desiredTarget);
      return;
    }
    startShadowLoad(desiredTarget);
  }, [sameIdentity, targetName, targetEntryID, targetReference, targetSha, autoSwap, cssOnlyUpdate, activeStatus, startShadowLoad]);

  const handleSlotReady = useCallback(
    (slotId: number, slotTarget: Extract<ViewTarget, { kind: "plugin" }>) => {
      if (slotId === activeSlotIdRef.current) {
        appliedShaRef.current = slotTarget.sha;
        setActiveStatus("ready");
        setActiveError("");
        onStatusChange?.("ready");
        return;
      }
      if (slotId !== shadowSlotIdRef.current) return;
      const desired = latestTargetRef.current;
      if (slotTarget.name !== desired.name || slotTarget.entryID !== desired.entryID) {
        setSlots((prev) => prev.filter((slot) => slot.id !== slotId));
        setShadowSlotId(null);
        return;
      }
      if (userTypingRef.current) {
        setSlots((prev) => prev.filter((slot) => slot.id !== slotId));
        setShadowSlotId(null);
        setDeferredTarget(desired);
        return;
      }
      if (slotTarget.sha !== desired.sha) {
        startShadowLoad(desired);
        return;
      }
      appliedShaRef.current = slotTarget.sha;
      setActiveSlotId(slotId);
      setShadowSlotId(null);
      setSlots((prev) => prev.filter((slot) => slot.id === slotId));
      setActiveStatus("ready");
      setActiveError("");
      setShadowError("");
      onStatusChange?.("ready");
    },
    [onStatusChange, startShadowLoad],
  );

  const handleSlotError = useCallback(
    (slotId: number, err: string) => {
      if (slotId === activeSlotIdRef.current) {
        setActiveStatus("error");
        setActiveError(err);
        onStatusChange?.("error");
        return;
      }
      if (slotId === shadowSlotIdRef.current) {
        setSlots((prev) => prev.filter((slot) => slot.id !== slotId));
        setShadowSlotId(null);
        setShadowError(err);
      }
    },
    [onStatusChange],
  );

  const handleUserTypingChange = useCallback((typing: boolean) => {
    userTypingRef.current = typing;
  }, []);

  const handleRetryActive = useCallback(() => {
    const nextID = ++seqRef.current;
    const current = latestTargetRef.current;
    setSlots([{ id: nextID, target: current }]);
    setActiveSlotId(nextID);
    setShadowSlotId(null);
    setActiveStatus("loading");
    setActiveError("");
    setShadowError("");
    appliedShaRef.current = current.sha;
    cssFetchKeyRef.current = null;
  }, []);

  const bannerError = viewError || shadowError;

  return (
    <div className={cn("relative flex h-full min-h-0 flex-1 flex-col overflow-hidden", className)} data-shadow-view-frame="">
      {bannerError && (
        <div
          role="status"
          data-keep-last-good-error=""
          className="flex shrink-0 items-start gap-2 border-b bg-warning-soft px-3 py-1.5 text-xs text-warning"
        >
          <AlertCircle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <div className="min-w-0 flex-1">
            <span className="font-medium">{pt("BuildErrorBanner")}: </span>
            <code className="break-all font-mono text-[11px]">{bannerError}</code>
          </div>
        </div>
      )}
      {deferredTarget && (
        <div
          role="status"
          data-deferred-update-badge=""
          className="absolute top-2 right-2 z-20 flex items-center gap-1.5 rounded-control border bg-card/95 px-2 py-1 text-xs shadow-sm backdrop-blur-xs"
        >
          <Badge tone="primary">{pt("ViewUpdateAvailable")}</Badge>
          <Button type="button" size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={() => startShadowLoad(deferredTarget)}>
            <RotateCw className="size-3" aria-hidden />
            {pt("Reload")}
          </Button>
        </div>
      )}
      <div className="relative min-h-0 flex-1">
        {activeStatus === "loading" && <ViewLoadingOverlay />}
        {slots.map((slot) => {
          const isActive = slot.id === activeSlotId;
          return (
            <div
              key={slot.id}
              data-shadow-slot={isActive ? "active" : "preload"}
              aria-hidden={isActive ? undefined : true}
              className={
                isActive
                  ? cn("absolute inset-0", activeStatus === "error" && "pointer-events-none invisible")
                  : "pointer-events-none invisible absolute inset-0 -z-10"
              }
            >
              <ShadowSlotFrame
                slotId={slot.id}
                target={slot.target}
                title={title}
                context={context}
                ownPageIDs={ownPageIDs}
                visible={isActive && activeStatus !== "error"}
                handshakeTimeoutMs={handshakeTimeoutMs}
                onReady={handleSlotReady}
                onError={handleSlotError}
                onLogsChange={isActive ? onLogsChange : undefined}
                onUserTypingChange={isActive ? handleUserTypingChange : undefined}
                updateCSSRef={isActive ? updateCSSRef : undefined}
              />
            </div>
          );
        })}
        {activeStatus === "error" && (
          <div className="absolute inset-0 z-10 bg-background">
            <ViewErrorCard error={activeError || pt("ViewCrashedTitle")} onReload={handleRetryActive} />
          </div>
        )}
      </div>
    </div>
  );
}

/** Shared titled inline panel card used by entity.detail and record.detail slots. */
export function InlinePluginCard({
  title, icon, sectionDataAttr, frameProps,
}: {
  title: string;
  icon?: PluginIconSpec;
  sectionDataAttr: Record<string, string>;
  frameProps: InlinePluginFrameProps;
}) {
  return (
    <ViewErrorBoundary fallbackTitle={title}>
      <section {...sectionDataAttr} aria-label={title} className="grid gap-2 rounded-card border bg-card p-3">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <PluginIcon icon={icon} className="size-3.5 shrink-0" />
          <span className="truncate">{title}</span>
        </div>
        <InlinePluginFrame {...frameProps} />
      </section>
    </ViewErrorBoundary>
  );
}
