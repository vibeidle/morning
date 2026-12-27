import { useQuery } from "@tanstack/react-query";
import { Link, useLocation, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import {
  ArrowUpRight,
  Database,
  MessagesSquare,
  RefreshCw,
  Sparkles,
  Users,
  Wrench,
} from "lucide-react";
import { useCallback, useMemo, useRef, useState } from "react";
import { ChannelTasksCard, LocalAgentOverviewPanel } from "@/components/channel/channel-overview-cards";
import { channelPlatformActions } from "@/components/channel/channel-platform-actions";
import { ChannelPluginHeaderActions, useChannelCustomSubnav, useChannelDraftInserter, useRequiredChannelWorkspace } from "@/components/channel/channel-workspace";
import { ContactProfile, GroupProfile } from "@/components/channel/directory-profiles";
import { ChannelIcon } from "@/components/channel-icon";
import { StatusBadge } from "@/components/common";
import { PageHeader, type BreadcrumbSegment } from "@/components/layout/page";
import {
  DefaultViewBypassBanner,
  ReplacedPageView,
} from "@/components/plugins/replaced-page-view";
import { SandboxedViewRuntime } from "@/components/plugins/sandboxed-view-runtime";
import { useViewShellHeader } from "@/components/plugins/use-view-shell-header";
import { directoryRecordQuery } from "@/components/source-avatar";
import { SummarizeDialog } from "@/components/summarize-dialog";
import { Button } from "@/components/ui/button";
import { EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import type { Channel, Contact, Group } from "@/lib/api";
import { canReadChannel, canWriteChannel, useSession } from "@/lib/auth";
import {
  channelLabel,
  hasCustomChannelView,
  useChannelSyncMutation,
  useReadOnlyChannels,
  type ChannelTraits,
} from "@/lib/channels";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import { listReplacementCandidates, resolveReplacement, useServerReplacementOrder } from "@/lib/plugin-replacements";
import { extractViewRouteState, useHostLayout, type ViewTarget } from "@/lib/plugin-session";
import { pluginListQuery } from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatIdentityURI } from "@/lib/workspace";
import { channelsText } from "@/locales/channels";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

/** BuiltinChannelOverview renders the Morning-owned landing canvas for built-in and generic fallback Channels. */
function BuiltinChannelOverview({
  channel,
  traits,
  canRead,
  isAdmin,
  toolsError,
}: {
  channel: Channel;
  traits: ChannelTraits;
  canRead: boolean;
  isAdmin: boolean;
  toolsError?: boolean;
}) {
  const localAgent = isLocalAgentChannelType(channel.type);
  const hasIssue = Boolean(channel.processError || channel.toolsError);
  const showTasks = canRead && !channel.remote;
  const isToolOnly = traits.toolsResolved && !toolsError && !traits.hasSessions && !traits.hasDirectory;

  return (
    <div className="mx-auto grid w-full min-w-0 max-w-4xl content-start gap-4 px-4 py-4 docked:px-6 docked:py-5">
      <div className={cn("grid gap-3", showTasks && "md:grid-cols-2")}>
        <div className={cn("flex flex-col gap-2 rounded-card border bg-card p-3.5", hasIssue && "border-warning/60")}>
          <h2 className="text-xs font-medium text-muted-foreground">{channelsText.connectionAndSource}</h2>
          <div className="flex flex-wrap items-center gap-2">
            <ChannelIcon type={channel.type} icon={channel.icon} size={16} tone="tinted" />
            <StatusBadge status={channel.online ? "online" : "offline"} />
            <span className="font-mono text-xs text-muted-foreground">{channel.type}</span>
          </div>
          <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
            {channel.morningName && <span>{channel.morningName}{channel.remote ? channelsText.remoteSuffix : ""}</span>}
            {channel.accountID && <span className="truncate font-mono">{channel.accountID}</span>}
          </div>
          {hasIssue && (
            <p className="text-xs text-destructive break-words">{channel.processError || channel.toolsError}</p>
          )}
        </div>

        {showTasks && <ChannelTasksCard channelID={channel.id} online={!!channel.online} />}
      </div>

      {localAgent && isAdmin && <LocalAgentOverviewPanel channel={channel} />}

      {!channel.online && !localAgent && (traits.hasBackup || traits.hasDirectory) && (
        <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
          <Database className="size-3.5 shrink-0" aria-hidden />
          {channelsText.whileTheAccountIsOffline}
        </p>
      )}

      {isToolOnly && (
        <EmptyState
          icon={<Wrench />}
          title={channelsText.toolOnlyOverviewHint}
          action={
            <Button asChild size="sm" variant="outline">
              <Link to="/channels/$channelID/tools" params={{ channelID: channel.id }} search={{}}>
                <Wrench className="size-3.5" aria-hidden />
                {channelsText.openTools}
              </Link>
            </Button>
          }
        />
      )}
    </div>
  );
}

/**
 * ChannelDetailPage hosts the Channel landing overview (custom document or built-in overview)
 * and the master-detail Contacts/Groups detail canvas when ?tab=directory is active.
 */
export default function ChannelDetailPage() {
  const locale = useLocale();
  const { user, isAdmin } = useSession();
  const navigate = useNavigate();
  const location = useLocation();
  const params = useParams({ strict: false });
  const search = useSearch({ strict: false }) as {
    tab?: string;
    dir?: "contacts" | "groups";
    contact?: string;
    group?: string;
    session?: string;
    message?: string;
    at?: string;
    view?: string;
    defaultView?: string | number;
  };
  const channelID = typeof params.channelID === "string" ? params.channelID : "";
  const canRead = canReadChannel(user, channelID);
  const workspace = useRequiredChannelWorkspace();
  const hostLayout = useHostLayout();
  const pluginCatalog = useQuery({ ...pluginListQuery(true), enabled: isAdmin });

  const { channelQuery, channel: c, traits, toolsQuery, view } = workspace;
  const hasChannelReplacer = Boolean(
    isAdmin && c?.type && listReplacementCandidates(pluginCatalog.data, `channel:${c.type}`, locale, isAdmin).length > 0,
  );
  const { orderMap: replacementOrder, isReady: replacementReady } = useServerReplacementOrder(hasChannelReplacer);

  const readOnlyChannels = useReadOnlyChannels(c ? [c] : []);
  const canWrite = Boolean(c && canWriteChannel(user, c.id) && !readOnlyChannels.has(c.id));

  const sessionListFilter = useMemo(() => {
    const items = toolsQuery.data?.items ?? [];
    const spec = items.find((item) => item.name === "session.list");
    const root = spec?.inputSchema as { properties?: { filter?: { properties?: Record<string, unknown> } } } | undefined;
    return root?.properties?.filter?.properties ?? {};
  }, [toolsQuery.data?.items]);

  const selectedGroupID = view.surface === "builtin" && search.tab === "directory" ? search.group : undefined;
  const selectedContactID = view.surface === "builtin" && search.tab === "directory" && !selectedGroupID ? search.contact : undefined;

  const selectedContactQuery = useQuery({
    ...directoryRecordQuery("contact", channelID, selectedContactID ?? ""),
    enabled: Boolean(channelID && selectedContactID),
  });
  const selectedGroupQuery = useQuery({
    ...directoryRecordQuery("group", channelID, selectedGroupID ?? ""),
    enabled: Boolean(channelID && selectedGroupID),
  });

  const viewInsertDraftRef = useRef<((text: string) => Promise<boolean>) | null>(null);
  const [summarizeTarget, setSummarizeTarget] = useState<{ sessionID: string; name?: string } | null>(null);
  const sync = useChannelSyncMutation(channelID);

  const customViewTarget = useMemo<ViewTarget | null>(() => {
    if (!canRead || !c || view.surface !== "custom" || !hasCustomChannelView(c)) return null;
    const ui = c.uiManifest.ui;
    const activeSha = ui.bundle && ui.bundleSHA256 ? ui.bundleSHA256 : ui.sha256;
    const capabilities = ui.capabilities?.media ? (["media"] as const) : undefined;
    return {
      kind: "channel",
      channelID: c.id,
      sha: activeSha,
      entrySHA256: ui.sha256,
      assets: ui.assets,
      documentRef: ui.document,
      header: ui.header,
      ...(capabilities ? { capabilities } : {}),
    };
  }, [canRead, c, view.surface]);

  const { setSubnavOpen } = workspace;

  const handleSubnavOpenChange = useCallback(
    (open: boolean) => {
      setSubnavOpen(open);
    },
    [setSubnavOpen],
  );

  const isBuiltin = view.surface === "builtin";
  const showDirectory = isBuiltin && canRead && view.modes.includes("directory");
  const waitingDirectory = isBuiltin && search.tab === "directory" && view.directoryPending;
  const directoryToolsError =
    isBuiltin && search.tab === "directory" && canRead && Boolean(c?.online && toolsQuery.isError) && !waitingDirectory;
  const isDirectoryCanvas = isBuiltin && search.tab === "directory" && showDirectory;
  const defaultViewBypassed = String(search.defaultView ?? "") === "1";
  const channelReplacementCandidates =
    isAdmin && c && !isDirectoryCanvas && !waitingDirectory && !directoryToolsError && c.type
      ? listReplacementCandidates(pluginCatalog.data, `channel:${c.type}`, locale, isAdmin, replacementOrder)
      : [];
  const channelReplacement =
    isAdmin && c && !isDirectoryCanvas && !waitingDirectory && !directoryToolsError && c.type
      ? resolveReplacement(pluginCatalog.data, `channel:${c.type}`, locale, isAdmin, replacementOrder)
      : null;
  const isCustomCanvas = !isDirectoryCanvas && !waitingDirectory && !directoryToolsError && customViewTarget !== null;
  const showOfflineBadge = Boolean(c && (!c.online || c.processState === "failed"));
  const showPluginHeaderControls = isAdmin && (workspace.headerActions.length > 0 || workspace.asidePanels.length > 0);
  const {
    customHeader,
    headerStatus,
    overflowActions: customOverflowActions,
    reloadToken: viewReloadToken,
    viewActionRef,
    handleStateChange: handleViewStateChange,
    handleHeaderChange,
    dispatchViewAction,
  } = useViewShellHeader({
    viewKey: channelID,
    active: isCustomCanvas,
    isAdmin,
    onReloadCatalog: () => channelQuery.refetch(),
    leadingStatus: showOfflineBadge && c ? <StatusBadge status={c.processState === "failed" ? "failed" : "offline"} /> : undefined,
    trailingStatus: showPluginHeaderControls ? <ChannelPluginHeaderActions /> : undefined,
    statusGapClassName: "gap-1",
  });

  useChannelCustomSubnav(workspace, Boolean(customViewTarget && customHeader?.subnav));

  const hasViewDraftTarget = Boolean(customViewTarget || (channelReplacement && !defaultViewBypassed));

  const handleInsertDraft = useMemo(
    () =>
      hasViewDraftTarget
        ? async (text: string): Promise<boolean> => {
            if (!viewInsertDraftRef.current) {
              return false;
            }
            return await viewInsertDraftRef.current(text);
          }
        : null,
    [hasViewDraftTarget],
  );
  useChannelDraftInserter(workspace, handleInsertDraft);

  const routeState = useMemo(() => extractViewRouteState(location.searchStr), [location.searchStr]);

  const customViewContext = useMemo(
    () => ({
      slot: "page" as const,
      channelID: c?.id,
      channelType: c?.type,
      locale,
      sessionID: search.session,
      messageID: search.message,
      at: search.at,
      view: search.view,
      ...(routeState.subpath ? { subpath: routeState.subpath } : {}),
      ...(routeState.params ? { params: routeState.params } : {}),
      canWrite,
      isAdmin,
      contextRevision: workspace.contextRevision,
      actions: isAdmin ? workspace.contextActions : [],
      layout: hostLayout,
      subnav: { docked: workspace.subnavDocked, open: workspace.subnavOpen },
    }),
    [
      c?.id,
      c?.type,
      locale,
      search.session,
      search.message,
      search.at,
      search.view,
      routeState,
      canWrite,
      isAdmin,
      workspace.contextRevision,
      workspace.contextActions,
      hostLayout,
      workspace.subnavDocked,
      workspace.subnavOpen,
    ],
  );

  if (channelQuery.error) {
    return (
      <div className="p-4 docked:p-6">
        <PageHeader title={channelsText.channels} />
        <LoadError resource="channel" error={channelQuery.error} onRetry={() => void channelQuery.refetch()} />
      </div>
    );
  }
  if (!c) {
    return (
      <div className="p-4 docked:p-6">
        <PageHeader title={channelsText.channels} />
        <Skeleton className="h-48" />
      </div>
    );
  }

  const selectedContact = selectedContactQuery.data as Contact | null | undefined;
  const selectedGroup = selectedGroupQuery.data as Group | null | undefined;

  if (channelReplacementCandidates.length > 0 && !replacementReady && !defaultViewBypassed) {
    return (
      <div className="flex h-full min-h-60 items-center justify-center text-muted-foreground">
        <Skeleton className="h-48 w-full max-w-lg" />
      </div>
    );
  }

  if (channelReplacement && !defaultViewBypassed) {
    const channelCrumbLabel = channelLabel(c, channelsText.channels);
    return (
      <div className="flex min-h-0 flex-1 overflow-hidden">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
          <ReplacedPageView
            candidate={channelReplacement}
            fallbackTitle={channelCrumbLabel}
            routeHost={{ kind: "channel", channelID: c.id }}
            channelID={c.id}
            channelType={c.type}
            sessionID={search.session}
            messageID={search.message}
            at={search.at}
            viewMode={search.view}
            canWrite={canWrite}
            contextRevision={workspace.contextRevision}
            actions={isAdmin ? workspace.contextActions : []}
            onInvokeAction={isAdmin ? workspace.invokeContextAction : undefined}
            insertDraftRef={viewInsertDraftRef}
            extraStatus={showPluginHeaderControls ? <ChannelPluginHeaderActions /> : undefined}
            extraMore={channelPlatformActions(c.id, undefined, { isAdmin })}
            onSwitchToDefaultView={() =>
              void navigate({
                to: "/channels/$channelID",
                params: { channelID: c.id },
                search: { ...search, defaultView: "1" } as never,
              })
            }
            onReloadCatalog={() => {
              void pluginCatalog.refetch();
            }}
          />
        </div>
      </div>
    );
  }

  const channelCrumbLabel = channelLabel(c, channelsText.channels);
  const channelRootSearch = defaultViewBypassed ? { defaultView: "1" as const } : {};
  const directoryRootSearch = defaultViewBypassed ? { tab: "directory", defaultView: "1" as const } : { tab: "directory" };
  let headerTitle = channelCrumbLabel;
  let headerCrumbs: BreadcrumbSegment[] | undefined;
  if (isDirectoryCanvas || waitingDirectory || directoryToolsError) {
    if (selectedContactID) {
      headerTitle = selectedContact?.displayName || selectedContact?.name || channelsText.contact;
      headerCrumbs = [
        { label: channelCrumbLabel, link: { to: "/channels/$channelID" as const, params: { channelID: c.id }, search: channelRootSearch } },
        { label: channelsText.directory, link: { to: "/channels/$channelID" as const, params: { channelID: c.id }, search: directoryRootSearch } },
      ];
    } else if (selectedGroupID) {
      headerTitle = selectedGroup?.displayName || selectedGroup?.name || channelsText.group;
      headerCrumbs = [
        { label: channelCrumbLabel, link: { to: "/channels/$channelID" as const, params: { channelID: c.id }, search: channelRootSearch } },
        { label: channelsText.directory, link: { to: "/channels/$channelID" as const, params: { channelID: c.id }, search: directoryRootSearch } },
      ];
    } else {
      headerTitle = channelsText.directory;
      headerCrumbs = [
        { label: channelCrumbLabel, link: { to: "/channels/$channelID" as const, params: { channelID: c.id }, search: channelRootSearch } },
      ];
    }
  } else if (isCustomCanvas && customHeader && (customHeader.title || (customHeader.crumbs && customHeader.crumbs.length > 0))) {
    headerTitle = customHeader.title || channelCrumbLabel;
    headerCrumbs = [
      { label: channelCrumbLabel, link: { to: "/channels/$channelID" as const, params: { channelID: c.id }, search: channelRootSearch } },
      ...(customHeader.crumbs ?? []).map((seg) => ({
        label: seg.label,
        onClick: () => dispatchViewAction({ kind: "crumb", id: seg.id }),
      })),
    ];
  }

  const secondary = [
    ...(isDirectoryCanvas && isAdmin && !c.remote && traits.hasSync
      ? [{ label: channelsText.fullSync, icon: RefreshCw, disabled: !c.online || sync.isPending, onClick: () => sync.mutate() }]
      : []),
    ...(isAdmin && search.session
      ? [{ label: channelsText.analyzeSummarize, icon: Sparkles, onClick: () => setSummarizeTarget({ sessionID: search.session!, name: headerTitle }) }]
      : []),
  ];

  const handleViewContactSessions = () => {
    if (!selectedContactID) return;
    const label = selectedContact?.displayName || selectedContact?.name || selectedContactID;
    if (c.online && "contactID" in sessionListFilter) {
      workspace.applySessionFilter({ contactID: selectedContactID }, { contactID: label });
    } else {
      workspace.setQuickKeyword(label);
    }
    void navigate({ to: "/channels/$channelID", params: { channelID: c.id }, search: channelRootSearch });
    workspace.revealSidebar();
  };

  const handleViewGroupSessions = () => {
    if (!selectedGroupID) return;
    const label = selectedGroup?.displayName || selectedGroup?.name || selectedGroupID;
    if (c.online && "groupID" in sessionListFilter) {
      workspace.applySessionFilter({ groupID: selectedGroupID }, { groupID: label });
    } else {
      workspace.setQuickKeyword(label);
    }
    void navigate({ to: "/channels/$channelID", params: { channelID: c.id }, search: channelRootSearch });
    workspace.revealSidebar();
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <PageHeader
        title={headerTitle}
        crumbs={headerCrumbs}
        status={headerStatus}
        secondary={secondary}
        more={[...customOverflowActions, ...channelPlatformActions(c.id, undefined, { isAdmin })]}
      />
      {channelReplacement && defaultViewBypassed && (
        <DefaultViewBypassBanner
          pluginName={channelReplacement.pluginName}
          onSwitchBack={() => {
            const nextSearch = { ...search };
            delete nextSearch.defaultView;
            void navigate({
              to: "/channels/$channelID",
              params: { channelID: c.id },
              search: nextSearch as never,
            });
          }}
        />
      )}

      {waitingDirectory ? (
        <div className="mx-auto grid w-full min-w-0 max-w-4xl content-start gap-4 px-4 py-4 docked:px-6 docked:py-5">
          <Skeleton className="h-48" />
        </div>
      ) : directoryToolsError ? (
        <div className="mx-auto grid w-full min-w-0 max-w-4xl content-start gap-4 px-4 py-4 docked:px-6 docked:py-5">
          <LoadError resource="tools" error={toolsQuery.error} onRetry={() => void toolsQuery.refetch()} />
        </div>
      ) : isDirectoryCanvas ? (
        <div className="mx-auto grid w-full min-w-0 max-w-4xl content-start gap-4 px-4 py-4 docked:px-6 docked:py-5">
          {selectedGroupID ? (
            <GroupProfile
              key={`group-${selectedGroupID}`}
              channel={c}
              groupID={selectedGroupID}
              canRefresh={Boolean(c.online && (traits.hasGroupGet || c.remote))}
              isAdmin={isAdmin}
              headerActions={(traits.hasSessions || isAdmin || (canRead && !c.remote)) ? (
                <div className="flex flex-wrap items-center gap-1.5">
                  {canRead && !c.remote && (
                    <Button asChild type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs">
                      <Link
                        to="/entities"
                        search={{ uri: formatIdentityURI(c.id, "group", selectedGroupID), scope: "all", tab: "overview" }}
                      >
                        <ArrowUpRight className="size-3.5" aria-hidden />
                        {entitiesText.openFullDetail}
                      </Link>
                    </Button>
                  )}
                  {isAdmin && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 px-2.5 text-xs"
                      onClick={() => setSummarizeTarget({ sessionID: selectedGroupID, name: headerTitle })}
                    >
                      <Sparkles className="size-3.5" aria-hidden />
                      {channelsText.analyzeSummarize}
                    </Button>
                  )}
                  {traits.hasSessions && (
                    <Button type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs" onClick={handleViewGroupSessions}>
                      <MessagesSquare className="size-3.5" aria-hidden />
                      {channelsText.viewSessions}
                    </Button>
                  )}
                </div>
              ) : undefined}
            />
          ) : selectedContactID ? (
            <ContactProfile
              key={`contact-${selectedContactID}`}
              channel={c}
              contactID={selectedContactID}
              canRefresh={Boolean(c.online && (traits.hasContactGet || c.remote))}
              isAdmin={isAdmin}
              headerActions={(traits.hasSessions || isAdmin || (canRead && !c.remote)) ? (
                <div className="flex flex-wrap items-center gap-1.5">
                  {canRead && !c.remote && (
                    <Button asChild type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs">
                      <Link
                        to="/entities"
                        search={{ uri: formatIdentityURI(c.id, "contact", selectedContactID), scope: "all", tab: "overview" }}
                      >
                        <ArrowUpRight className="size-3.5" aria-hidden />
                        {entitiesText.openFullDetail}
                      </Link>
                    </Button>
                  )}
                  {isAdmin && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 px-2.5 text-xs"
                      onClick={() => setSummarizeTarget({ sessionID: selectedContactID, name: headerTitle })}
                    >
                      <Sparkles className="size-3.5" aria-hidden />
                      {channelsText.analyzeSummarize}
                    </Button>
                  )}
                  {traits.hasSessions && (
                    <Button type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs" onClick={handleViewContactSessions}>
                      <MessagesSquare className="size-3.5" aria-hidden />
                      {channelsText.viewSessions}
                    </Button>
                  )}
                </div>
              ) : undefined}
            />
          ) : (
            <EmptyState
              icon={<Users />}
              title={channelsText.selectContactOrGroup}
              action={!workspace.subnavOpen ? (
                <Button type="button" variant="outline" size="sm" onClick={() => workspace.revealSidebar()}>
                  {channelsText.showList}
                </Button>
              ) : undefined}
            />
          )}
        </div>
      ) : customViewTarget ? (
        <div className="flex min-h-0 flex-1 overflow-hidden">
          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
            <SandboxedViewRuntime
              target={customViewTarget}
              zone="main"
              iframeTitle={formatMessage(channelsText.customViewTitle, {
                name: c.uiManifest?.ui?.title || channelCrumbLabel,
              })}
              hostLabel={channelCrumbLabel}
              context={customViewContext}
              reloadToken={viewReloadToken}
              onReloadRequest={() => {
                void channelQuery.refetch();
              }}
              onStateChange={handleViewStateChange}
              onHeaderChange={handleHeaderChange}
              onSubnavOpenChange={handleSubnavOpenChange}
              onInvokeAction={isAdmin ? workspace.invokeContextAction : undefined}
              actionRef={viewActionRef}
              insertDraftRef={viewInsertDraftRef}
            />
          </div>
        </div>
      ) : (
        <div className="flex min-h-0 flex-1 overflow-hidden">
          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
            <BuiltinChannelOverview
              channel={c}
              traits={traits}
              canRead={canRead}
              isAdmin={isAdmin}
              toolsError={Boolean(c.online && toolsQuery.isError)}
            />
          </div>
        </div>
      )}
      {summarizeTarget && (
        <SummarizeDialog
          open
          onOpenChange={(next) => { if (!next) setSummarizeTarget(null); }}
          channelID={c.id}
          sessionID={summarizeTarget.sessionID}
          targetName={summarizeTarget.name}
        />
      )}
    </div>
  );
}
