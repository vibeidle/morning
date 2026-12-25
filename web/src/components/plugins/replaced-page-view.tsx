import { useLocation, useNavigate } from "@tanstack/react-router";
import { Puzzle, RotateCw } from "lucide-react";
import { useMemo, type MutableRefObject, type ReactNode } from "react";
import { PageHeader, type Action, type BreadcrumbSegment } from "@/components/layout/page";
import { SandboxedViewRuntime } from "@/components/plugins/sandboxed-view-runtime";
import { useViewShellHeader } from "@/components/plugins/use-view-shell-header";
import { Button } from "@/components/ui/button";
import { useSession } from "@/lib/auth";
import type { PluginReplacementCandidate } from "@/lib/plugin-replacements";
import {
  extractViewRouteState,
  useHostLayout,
  type InvokePluginActionRequest,
  type MorningContextAction,
  type PluginViewContext,
  type ViewRouteHost,
  type ViewTarget,
} from "@/lib/plugin-session";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

/**
 * ReplacedPageView renders a plugin page that replaces a host index route (channel:<type>, entities, workspace),
 * always keeping Morning's 44 px PageHeader and the permanent unforgeable `?` escape hatch.
 */
export function ReplacedPageView({
  candidate,
  fallbackTitle,
  channelID,
  channelType,
  sessionID,
  messageID,
  at,
  viewMode,
  canWrite,
  contextRevision = 1,
  actions,
  routeHost,
  extraStatus,
  extraMore = [],
  onInvokeAction,
  insertDraftRef,
  onSwitchToDefaultView,
  onReloadCatalog,
}: {
  candidate: PluginReplacementCandidate;
  fallbackTitle: string;
  channelID?: string;
  channelType?: string;
  sessionID?: string;
  messageID?: string;
  at?: string;
  viewMode?: string;
  canWrite?: boolean;
  contextRevision?: number;
  actions?: MorningContextAction[];
  routeHost?: ViewRouteHost;
  extraStatus?: ReactNode;
  extraMore?: Action[];
  onInvokeAction?: (invocation: InvokePluginActionRequest) => void | Promise<void>;
  insertDraftRef?: MutableRefObject<((text: string) => Promise<boolean>) | null>;
  onSwitchToDefaultView?: () => void;
  onReloadCatalog?: () => void;
}) {
  const locale = useLocale();
  const { isAdmin } = useSession();
  const hostLayout = useHostLayout();
  const navigate = useNavigate();
  const location = useLocation();
  const routeState = useMemo(() => extractViewRouteState(location.searchStr), [location.searchStr]);
  const {
    customHeader,
    headerStatus,
    overflowActions: customOverflowActions,
    reloadToken,
    viewActionRef,
    handleStateChange,
    handleHeaderChange,
    handleReload,
    dispatchViewAction,
  } = useViewShellHeader({
    viewKey: candidate.key,
    isAdmin,
    onReloadCatalog,
    trailingStatus: extraStatus,
  });

  const target = useMemo<ViewTarget>(
    () => ({
      kind: "plugin",
      name: candidate.pluginName,
      entryID: candidate.pageID,
      sha: candidate.digest,
    }),
    [candidate.pluginName, candidate.pageID, candidate.digest],
  );

  const resolvedRouteHost = useMemo<ViewRouteHost>(() => {
    if (routeHost) return routeHost;
    if (candidate.target.startsWith("channel:") && channelID) {
      return { kind: "channel", channelID };
    }
    if (candidate.target === "entities") {
      return { kind: "entities" };
    }
    if (candidate.target === "workspace") {
      return { kind: "workspace" };
    }
    return { kind: "plugin" };
  }, [routeHost, candidate.target, channelID]);

  const context = useMemo<PluginViewContext>(
    () => ({
      slot: "page",
      ...(channelID ? { channelID } : {}),
      ...(channelType ? { channelType } : {}),
      ...(sessionID ? { sessionID } : {}),
      ...(messageID ? { messageID } : {}),
      ...(at ? { at } : {}),
      ...(viewMode ? { view: viewMode } : {}),
      ...(routeState.subpath ? { subpath: routeState.subpath } : {}),
      ...(routeState.params ? { params: routeState.params } : {}),
      ...(canWrite !== undefined ? { canWrite } : {}),
      locale,
      isAdmin,
      contextRevision,
      ...(actions ? { actions } : {}),
      layout: hostLayout,
    }),
    [channelID, channelType, sessionID, messageID, at, viewMode, routeState, canWrite, locale, isAdmin, contextRevision, actions, hostLayout],
  );

  const headerTitle = customHeader?.title || candidate.title || fallbackTitle;
  const headerCrumbs: BreadcrumbSegment[] | undefined = customHeader?.crumbs?.length
    ? customHeader.crumbs.map((seg) => ({
        label: seg.label,
        onClick: () => dispatchViewAction({ kind: "crumb", id: seg.id }),
      }))
    : undefined;

  return (
    <div
      data-page-content=""
      data-replaced-by={candidate.pluginName}
      data-replaced-target={candidate.target}
      className="flex h-full min-h-0 flex-1 flex-col overflow-hidden"
    >
      <PageHeader
        title={headerTitle}
        crumbs={headerCrumbs}
        status={headerStatus}
        help={
          <div className="grid gap-2">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="font-semibold text-foreground">
                {formatMessage(pt("ProvidedBy"), { name: candidate.pluginName })}
              </span>
              {onSwitchToDefaultView && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-7 px-2 text-xs"
                  onClick={onSwitchToDefaultView}
                >
                  {pt("SwitchToDefaultView")}
                </Button>
              )}
            </div>
          </div>
        }
        more={[
          ...customOverflowActions,
          {
            label: pt("ReloadView"),
            icon: RotateCw,
            separatorBefore: customOverflowActions.length > 0,
            onClick: handleReload,
          },
          {
            label: pt("ManagePlugins"),
            icon: Puzzle,
            onClick: () =>
              void navigate({
                to: "/settings/plugins/installed/$name",
                params: { name: candidate.pluginName },
                search: {},
              }),
          },
          ...extraMore,
        ]}
      />
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <SandboxedViewRuntime
          target={target}
          zone="main"
          routeHost={resolvedRouteHost}
          ownPageIDs={candidate.ownPageIDs}
          iframeTitle={formatMessage(pt("ViewTitle"), { name: candidate.pluginName })}
          hostLabel={candidate.title}
          context={context}
          pinned={candidate.keepAlive}
          reloadToken={reloadToken}
          onReloadRequest={onReloadCatalog}
          onStateChange={handleStateChange}
          onHeaderChange={handleHeaderChange}
          onInvokeAction={onInvokeAction}
          actionRef={viewActionRef}
          insertDraftRef={insertDraftRef}
        />
      </div>
    </div>
  );
}

/** DefaultViewBypassBanner lets administrators return to the active plugin replacement after using ?defaultView=1. */
export function DefaultViewBypassBanner({
  pluginName,
  onSwitchBack,
}: {
  pluginName: string;
  onSwitchBack: () => void;
}) {
  return (
    <div
      role="status"
      className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b bg-muted/40 px-4 py-1.5 text-xs text-muted-foreground"
    >
      <span>{formatMessage(pt("UsingDefaultView"), { name: pluginName })}</span>
      <Button type="button" variant="outline" size="sm" className="h-6 px-2 text-xs" onClick={onSwitchBack}>
        {pt("SwitchToPluginView")}
      </Button>
    </div>
  );
}
