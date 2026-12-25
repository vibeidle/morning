import { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { QueryClientContext } from "@tanstack/react-query";
import * as TanStackRouter from "@tanstack/react-router";
import { useNavigate } from "@tanstack/react-router";
import type { Principal } from "./api";
import { useEvidencePeek } from "./evidence-peek-context";
import { events, useEvents, type CloudEvent } from "./events";
import { useFileDropHandles } from "./file-upload";
import { pt } from "@/locales/plugins";
import { createInitialSessionState, ViewBridgeSession, type ViewSessionState } from "./view-bridge/session";
import {
  buildViewDocumentUrl,
  currentHostColorScheme,
  DEFAULT_HANDSHAKE_TIMEOUT_MS,
  viewTargetKey,
  type LoadedViewInstance,
  type NavigateFn,
  type PluginViewContext,
  type PluginViewLayout,
  type RouterLocationSnapshot,
  type UseStatelessViewOptions,
  type ViewBridgeLiveState,
  type ViewHeaderActionEvent,
  type ViewPoolZone,
  type ViewTarget,
} from "./view-bridge/types";

export * from "./view-bridge/types";
export { extractViewRouteState, sanitizePublishedContext, sanitizeViewHeader, type BridgeContractParity } from "./view-bridge/validators";
export { ViewBridgeSession } from "./view-bridge/session";

const LAYOUT_QUERIES = {
  docked: "(min-width: 720px)",
  subnav: "(min-width: 960px)",
  wide: "(min-width: 1240px)",
} as const;

let cachedLayoutSnapshot: PluginViewLayout = { docked: true, subnav: true, wide: true };

function getHostLayoutSnapshot(): PluginViewLayout {
  const match = (query: string) =>
    typeof window !== "undefined" && typeof window.matchMedia === "function" ? window.matchMedia(query).matches : true;
  const docked = match(LAYOUT_QUERIES.docked);
  const subnav = match(LAYOUT_QUERIES.subnav);
  const wide = match(LAYOUT_QUERIES.wide);
  if (
    cachedLayoutSnapshot.docked !== docked ||
    cachedLayoutSnapshot.subnav !== subnav ||
    cachedLayoutSnapshot.wide !== wide
  ) {
    cachedLayoutSnapshot = { docked, subnav, wide };
  }
  return cachedLayoutSnapshot;
}

function subscribeHostLayout(listener: () => void): () => void {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return () => {};
  const medias = Object.values(LAYOUT_QUERIES).map((query) => window.matchMedia(query));
  for (const media of medias) media.addEventListener("change", listener);
  return () => {
    for (const media of medias) media.removeEventListener("change", listener);
  };
}

/** useHostLayout tracks the host window breakpoint booleans mirrored to data-morning-* attributes inside views. */
export function useHostLayout(): PluginViewLayout {
  return useSyncExternalStore(subscribeHostLayout, getHostLayoutSnapshot, getHostLayoutSnapshot);
}

type OptionalRouterHandle = { state?: { location?: RouterLocationSnapshot } };

/**
 * useOptionalRouter reads the static TanStack Router handle without subscribing to location
 * changes, falling back cleanly when tests mock @tanstack/react-router without useRouter.
 */
const useOptionalRouter: () => OptionalRouterHandle | undefined = (() => {
  try {
    const hook = (TanStackRouter as Record<string, unknown>).useRouter;
    if (typeof hook === "function") {
      return () => {
        try {
          return (hook as (opts?: { warn?: boolean }) => OptionalRouterHandle | undefined)({ warn: false });
        } catch {
          return undefined;
        }
      };
    }
  } catch {
    return () => undefined;
  }
  return () => undefined;
})();

/**
 * useStatelessView manages a single stateless sandboxed iframe (plugin or Channel custom UI)
 * across strictly 3 runtime states (`loading | ready | error`), binding a dedicated MessageChannel
 * strictly verified against the iframe's contentWindow with per-request backend authorization.
 */
export function useStatelessView(target: ViewTarget | null, options?: UseStatelessViewOptions) {
  const navigate = useNavigate();
  const router = useOptionalRouter();
  const evidencePeek = useEvidencePeek();
  const hostLayout = useHostLayout();
  const queryClient = useContext(QueryClientContext);
  const principal = queryClient?.getQueryData<Principal | null>(["me"]) ?? undefined;
  const visible = options?.visible ?? true;
  const zone: ViewPoolZone = options?.zone ?? "main";
  const handshakeTimeoutMs = options?.handshakeTimeoutMs ?? DEFAULT_HANDSHAKE_TIMEOUT_MS;
  const allowSuggestions = options?.allowSuggestions ?? false;
  const resolvedViewerKey = options?.viewerKey ?? (principal?.admin ? "admin" : principal?.apiKeyID);
  const resolvedOptions = resolvedViewerKey && !options?.viewerKey ? { ...options, viewerKey: resolvedViewerKey } : options;

  const baseContext: PluginViewContext =
    options?.context ?? {
      slot: "page",
      ...(target?.kind === "plugin"
        ? { reference: target.reference }
        : target?.kind === "channel"
          ? { channelID: target.channelID }
          : {}),
    };
  const currentContext: PluginViewContext = baseContext.layout ? baseContext : { ...baseContext, layout: hostLayout };

  const liveState: ViewBridgeLiveState = { context: currentContext, visible, zone, allowSuggestions, options: resolvedOptions };
  const liveRef = useRef({ target, navigate: navigate as unknown as NavigateFn, router, evidencePeek, state: liveState });
  liveRef.current = { target, navigate: navigate as unknown as NavigateFn, router, evidencePeek, state: liveState };

  const nextTargetKey = viewTargetKey(target);
  const [loaded, setLoaded] = useState<LoadedViewInstance | null>(() =>
    target ? { targetKey: nextTargetKey, target, sha: target.sha, reloadCount: 0, scheme: currentHostColorScheme() } : null,
  );
  const [sessionState, setSessionState] = useState<ViewSessionState>(() => createInitialSessionState(target));

  if (
    target &&
    (!loaded ||
      loaded.targetKey !== nextTargetKey ||
      (target.kind === "channel" &&
        (target.sha !== loaded.sha ||
          (loaded.target.kind === "channel" &&
            (target.entrySHA256 ?? target.sha) !== (loaded.target.entrySHA256 ?? loaded.target.sha)))))
  ) {
    const nextReloadCount = loaded && loaded.targetKey === nextTargetKey ? loaded.reloadCount + 1 : 0;
    setLoaded({ targetKey: nextTargetKey, target, sha: target.sha, reloadCount: nextReloadCount, scheme: currentHostColorScheme() });
    setSessionState(createInitialSessionState(target));
  } else if (!target && loaded !== null) {
    setLoaded(null);
    setSessionState(createInitialSessionState(null));
  }

  const iframe = useRef<HTMLIFrameElement>(null);
  const sessionRef = useRef<ViewBridgeSession | null>(null);
  const activeInstance = loaded && !sessionState.closed ? loaded : null;
  const instanceKey = activeInstance ? `${activeInstance.targetKey}#${activeInstance.sha}#${activeInstance.reloadCount}` : "";
  const activeInstanceRef = useRef(activeInstance);
  activeInstanceRef.current = activeInstance;
  const hasActiveTarget = Boolean(activeInstance);
  const isChannelTarget = activeInstance?.target.kind === "channel";

  useLayoutEffect(() => {
    const instance = activeInstanceRef.current;
    if (!instance) return;
    const session = new ViewBridgeSession(
      instance,
      {
        getIframe: () => iframe.current,
        getLive: () => liveRef.current.state,
        getLocation: () => liveRef.current.router?.state?.location,
        navigate: (navOpts) => liveRef.current.navigate(navOpts),
        openEvidence: (uri) => {
          if (!liveRef.current.evidencePeek.available) return false;
          liveRef.current.evidencePeek.openEvidence(uri);
          return true;
        },
        onInlineFallback: () => {
          setLoaded((prev) => {
            if (!prev || prev.inlineKit) return prev;
            return {
              ...prev,
              inlineKit: true,
              reloadCount: prev.reloadCount + 1,
            };
          });
          setSessionState(createInitialSessionState(liveRef.current.target));
        },
        handshakeTimeoutMs,
      },
      setSessionState,
    );
    sessionRef.current = session;
    session.start();
    return () => {
      session.dispose();
      if (sessionRef.current === session) sessionRef.current = null;
    };
  }, [instanceKey, handshakeTimeoutMs]);

  useEffect(() => {
    if (!allowSuggestions) sessionRef.current?.clearPublishedContext();
  }, [allowSuggestions]);

  useEffect(() => {
    sessionRef.current?.syncVisibility(visible);
  }, [visible]);

  useEffect(() => {
    sessionRef.current?.syncContext(currentContext);
  }, [currentContext]);

  useFileDropHandles((detail) => sessionRef.current?.handleFileDrop(detail), visible && isChannelTarget && zone === "main");

  const onCloudEvent = useCallback((event: CloudEvent) => sessionRef.current?.handleCloudEvent(event), []);
  const onStreamResync = useCallback(() => sessionRef.current?.handleStreamResync(), []);
  useEvents(onCloudEvent, onStreamResync, hasActiveTarget);

  useEffect(() => {
    if (!hasActiveTarget) return;
    return events.onGap((event) => sessionRef.current?.handleCloudEvent(event));
  }, [hasActiveTarget]);

  const reload = useCallback(() => {
    sessionRef.current?.dispose();
    sessionRef.current = null;
    if (liveRef.current.state.visible) liveRef.current.state.options?.onHeaderChange?.(null);
    const current = liveRef.current.target;
    setSessionState(createInitialSessionState(current));
    if (current) {
      setLoaded((prev) => ({
        targetKey: viewTargetKey(current),
        target: current,
        sha: current.sha,
        reloadCount: (prev?.reloadCount ?? 0) + 1,
        scheme: currentHostColorScheme(),
      }));
    }
  }, []);

  const clearLogs = useCallback(() => sessionRef.current?.clearLogs(), []);
  const insertDraft = useCallback((text: string) => sessionRef.current?.insertDraft(text) ?? Promise.resolve(false), []);
  const dispatchAction = useCallback((event: ViewHeaderActionEvent) => sessionRef.current?.dispatchAction(event), []);
  const updateCSS = useCallback((cssText: string) => sessionRef.current?.updateCSS(cssText) ?? false, []);
  const onLoad = useCallback(() => sessionRef.current?.handleIframeLoad(), []);

  const error = sessionState.errorKey ? pt(sessionState.errorKey) : sessionState.rawError;
  const documentUrl = activeInstance
    ? buildViewDocumentUrl(activeInstance.target, activeInstance.sha, activeInstance.scheme, activeInstance.inlineKit)
    : null;
  const hasUpdate = Boolean(
    (target?.kind === "plugin" && target.sha && loaded?.sha && target.sha !== loaded.sha) || sessionState.staleUpdate,
  );

  const recentErrors = useMemo(() => sessionState.logs.slice(-20), [sessionState.logs]);

  return {
    documentUrl,
    frameKey: instanceKey,
    hasUpdate,
    status: sessionState.status,
    error,
    ready: sessionState.status === "ready",
    visualReady: sessionState.status === "ready" && sessionState.headerSettled,
    logs: sessionState.logs,
    recentErrors,
    userTyping: sessionState.userTyping,
    clearLogs,
    publishedContext: allowSuggestions ? sessionState.publishedContext : null,
    contentHeight: sessionState.contentHeight,
    header: sessionState.header,
    iframe,
    reload,
    insertDraft,
    dispatchAction,
    updateCSS,
    onLoad,
  };
}

/** Extracts inline plugin <style> blocks (excluding morning-kit layers) from a rendered view document HTML string. */
export function extractPluginStylesFromHTML(html: string): string {
  const blocks: string[] = [];
  const styleRe = /<style\b[^>]*>([\s\S]*?)<\/style>/gi;
  let match: RegExpExecArray | null;
  while ((match = styleRe.exec(html)) !== null) {
    const css = match[1]?.trim() ?? "";
    if (!css) continue;
    if (css.includes("@layer morning-base") || css.includes("@layer morning-kit")) continue;
    blocks.push(css);
  }
  return blocks.join("\n");
}
