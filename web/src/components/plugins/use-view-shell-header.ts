import { createElement, useCallback, useRef, useState, type MutableRefObject, type ReactNode } from "react";
import type { Action } from "@/components/layout/page";
import { ViewShellHeaderStatus, type ViewRuntimeState } from "@/components/plugins/sandboxed-view-runtime";
import { HEADER_ICON_MAP } from "@/components/plugins/view-header-icons";
import type { ViewHeaderActionEvent, ViewHeaderSpec, ViewRuntimeStatus } from "@/lib/plugin-session";

export interface UseViewShellHeaderOptions {
  viewKey: string;
  active?: boolean;
  isAdmin: boolean;
  onReloadCatalog?: () => void | Promise<unknown>;
  leadingStatus?: ReactNode;
  trailingStatus?: ReactNode;
  statusGapClassName?: string;
}

export interface UseViewShellHeaderResult {
  customHeader: ViewHeaderSpec | null;
  headerStatus: ReactNode | undefined;
  overflowActions: Action[];
  viewStatus: ViewRuntimeStatus;
  hasUpdate: boolean;
  viewLogs: string[];
  reloadToken: number;
  viewActionRef: MutableRefObject<((event: ViewHeaderActionEvent) => void) | null>;
  handleStateChange: (state: ViewRuntimeState) => void;
  handleHeaderChange: (next: ViewHeaderSpec | null) => void;
  handleReload: () => void;
  dispatchViewAction: (event: ViewHeaderActionEvent) => void;
}

/**
 * useViewShellHeader manages the shared 44 px view shell header state: custom badges, inline
 * actions (first 3), overflow actions (remaining), Reload badge, admin diagnostics popover, and
 * reload token coordination across PluginViewPage, ReplacedPageView, and ChannelDetailPage.
 */
export function useViewShellHeader({
  viewKey,
  active = true,
  isAdmin,
  onReloadCatalog,
  leadingStatus,
  trailingStatus,
  statusGapClassName = "gap-1.5",
}: UseViewShellHeaderOptions): UseViewShellHeaderResult {
  const [reloadToken, setReloadToken] = useState(0);
  const [hasUpdate, setHasUpdate] = useState(false);
  const [viewStatus, setViewStatus] = useState<ViewRuntimeStatus>("loading");
  const [viewLogs, setViewLogs] = useState<string[]>([]);
  const clearLogsRef = useRef<() => void>(() => {});
  const viewActionRef = useRef<((event: ViewHeaderActionEvent) => void) | null>(null);
  const onReloadCatalogRef = useRef(onReloadCatalog);
  onReloadCatalogRef.current = onReloadCatalog;

  const [headerState, setHeaderState] = useState<{ key: string; spec: ViewHeaderSpec | null }>({
    key: viewKey,
    spec: null,
  });
  const customHeader = headerState.key === viewKey ? headerState.spec : null;

  const handleStateChange = useCallback((state: ViewRuntimeState) => {
    setViewStatus(state.status);
    setHasUpdate(state.hasUpdate);
    setViewLogs(state.logs);
    clearLogsRef.current = state.clearLogs;
  }, []);

  const handleHeaderChange = useCallback(
    (next: ViewHeaderSpec | null) => {
      setHeaderState({ key: viewKey, spec: next });
    },
    [viewKey],
  );

  const dispatchViewAction = useCallback((event: ViewHeaderActionEvent) => {
    viewActionRef.current?.(event);
  }, []);

  const handleReload = useCallback(() => {
    setHasUpdate(false);
    setViewLogs([]);
    setHeaderState({ key: viewKey, spec: null });
    const pending = onReloadCatalogRef.current?.();
    if (pending && typeof (pending as Promise<unknown>).finally === "function") {
      void (pending as Promise<unknown>).finally(() => {
        setReloadToken((n) => n + 1);
      });
    } else {
      setReloadToken((n) => n + 1);
    }
  }, [viewKey]);

  const handleClearLogs = useCallback(() => {
    clearLogsRef.current();
  }, []);

  const badges = active ? (customHeader?.badges ?? []) : [];
  const allActions = active ? (customHeader?.actions ?? []) : [];
  const inlineActions = allActions.slice(0, 3);
  const overflowActions: Action[] = allActions.slice(3).map((action) => ({
    label: action.label,
    icon: HEADER_ICON_MAP[action.icon],
    disabled: action.disabled,
    onClick: () => dispatchViewAction({ kind: "action", id: action.id }),
  }));
  const showUpdateBadge = active && hasUpdate;
  const showDiagnostics = active && isAdmin && viewLogs.length > 0;
  const hasStatusContent =
    Boolean(leadingStatus) ||
    Boolean(trailingStatus) ||
    showUpdateBadge ||
    badges.length > 0 ||
    inlineActions.length > 0 ||
    showDiagnostics;

  const headerStatus = hasStatusContent
    ? createElement(ViewShellHeaderStatus, {
        badges,
        inlineActions,
        hasUpdate: showUpdateBadge,
        onReload: handleReload,
        onAction: dispatchViewAction,
        logs: viewLogs,
        onClearLogs: handleClearLogs,
        showDiagnostics,
        leading: leadingStatus,
        trailing: trailingStatus,
        gapClassName: statusGapClassName,
      })
    : undefined;

  return {
    customHeader,
    headerStatus,
    overflowActions,
    viewStatus,
    hasUpdate,
    viewLogs,
    reloadToken,
    viewActionRef,
    handleStateChange,
    handleHeaderChange,
    handleReload,
    dispatchViewAction,
  };
}
