import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate, useParams } from "@tanstack/react-router";
import { AlertCircle, Download, ExternalLink, Pin, PinOff, Puzzle, RefreshCw, RotateCcw, RotateCw } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { SearchInput, StatusBadge } from "@/components/common";
import { PluginBoardPage } from "@/components/dashboard/plugin-board-page";
import { Page, PageHeader } from "@/components/layout/app-layout";
import type { BreadcrumbSegment } from "@/components/layout/page";
import { SandboxedViewRuntime, useViewActionDelivery } from "@/components/plugins/sandboxed-view-runtime";
import { useViewShellHeader } from "@/components/plugins/use-view-shell-header";
import PluginsInstalledView from "@/components/plugins/plugins-installed-view";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { client, errorMessage, unwrap } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { extractViewRouteState, useHostLayout, type ViewRouteHost, type ViewTarget } from "@/lib/plugin-session";
import {
  canAccessPluginViews,
  exportPluginBundle,
  isPagePinned,
  localizePluginText,
  localizePluginTitle,
  pluginKeys,
  pluginViewCatalogQuery,
  pluginViewConfigQuery,
  useVisiblePluginCatalog,
} from "@/lib/plugins";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shellText, wt } from "@/locales/workspace";

const PLUGIN_ROUTE_HOST: ViewRouteHost = { kind: "plugin" };

function ViewerPluginList({ navigate, enabled }: { navigate: (path: string) => void; enabled: boolean }) {
  const locale = useLocale();
  const [queryText, setQueryText] = useState("");
  const query = useQuery({ ...pluginViewCatalogQuery(), enabled });
  const allPackages = query.data ?? [];
  const normalized = queryText.trim().toLowerCase();
  const visiblePackages = allPackages.filter((pkg) => {
    if (!normalized) return true;
    return [
      pkg.name,
      pkg.title ?? "",
      pkg.description ?? "",
      pkg.version ?? "",
      ...Object.values(pkg.titles ?? {}),
      ...Object.values(pkg.descriptions ?? {}),
    ].some((value) =>
      value.toLowerCase().includes(normalized),
    );
  });

  return (
    <section className="grid gap-3" data-viewer-plugin-list="">
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          value={queryText}
          onChange={setQueryText}
          placeholder={pt("SearchPlaceholder")}
          className="min-w-44 flex-1 max-w-xs"
          delay={120}
        />
        <div className="ml-auto flex flex-wrap items-center gap-1.5">
          <Button
            size="sm"
            variant="outline"
            disabled={query.isFetching}
            onClick={() => void query.refetch()}
          >
            <RefreshCw className="size-3.5" /> {wt("Refresh")}
          </Button>
        </div>
      </div>

      {query.isPending ? (
        <div className="grid gap-2">
          <p role="status" className="sr-only">{wt("Loading")}</p>
          <Skeleton className="h-14" />
          <Skeleton className="h-14" />
        </div>
      ) : query.isError ? (
        <LoadError resource="plugins" error={query.error} onRetry={() => query.refetch()} />
      ) : !visiblePackages.length ? (
        <EmptyState
          icon={<Puzzle />}
          title={allPackages.length ? pt("NoMatchingPlugins") : wt("Empty")}
        />
      ) : (
        <div className="divide-y rounded-card border bg-card">
          {visiblePackages.map((pkg) => {
            const pages = (pkg.ui?.pages ?? []).filter((p) => !p.replaces);
            const firstPage = pages[0];
            const displayTitle = localizePluginTitle(pkg.title || pkg.name, pkg.titles, locale);
            const displayDescription = localizePluginText(pkg.description ?? "", pkg.descriptions, locale);
            return (
              <article key={pkg.name} className="flex flex-wrap items-center gap-3 px-4 py-3">
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-sm font-medium text-foreground">{displayTitle}</span>
                    <code className="text-xs text-muted-foreground">{pkg.version}</code>
                    {pkg.origin === "dev" && <Badge tone="primary">{pt("OriginDev")}</Badge>}
                    {pkg.origin === "local" && <Badge tone="outline">{pt("OriginLocal")}</Badge>}
                    {pkg.origin === "installed" && <Badge tone="outline">{pt("OriginInstalled")}</Badge>}
                    <StatusBadge status={pkg.enabled ? "enabled" : "disabled"} />
                  </div>
                  {displayDescription && <p className="mt-0.5 line-clamp-1 text-xs text-muted-foreground">{displayDescription}</p>}
                  {pages.length > 1 && (
                    <div className="mt-1.5 flex flex-wrap gap-1.5">
                      {pages.map((page) => (
                        <Button
                          key={page.id}
                          size="sm"
                          variant="outline"
                          onClick={() =>
                            navigate(`/plugins/${encodeURIComponent(pkg.name)}/${encodeURIComponent(page.id)}`)
                          }
                        >
                          <ExternalLink className="size-3.5" />{" "}
                          {localizePluginTitle(page.title, page.titles, locale)}
                        </Button>
                      ))}
                    </div>
                  )}
                </div>
                {firstPage && (
                  <div className="flex shrink-0 items-center gap-1.5 whitespace-nowrap">
                    <Button
                      size="sm"
                      variant="outline"
                      aria-label={formatMessage(pt("OpenPackageView"), { name: pkg.name })}
                      disabled={!pkg.enabled}
                      onClick={() =>
                        navigate(`/plugins/${encodeURIComponent(pkg.name)}/${encodeURIComponent(firstPage.id)}`)
                      }
                    >
                      <ExternalLink className="size-3.5" /> {pt("OpenView")}
                    </Button>
                  </div>
                )}
              </article>
            );
          })}
        </div>
      )}
    </section>
  );
}

export default function PluginsPage() {
  useLocale();
  const navigate = useNavigate();
  const { user, isAdmin } = useSession();
  const canView = canAccessPluginViews(user, isAdmin);
  if (isAdmin) {
    return <PluginsInstalledView />;
  }
  return (
    <Page width="settings">
      <PageHeader title={pt("Title")} />
      <ViewerPluginList navigate={(href) => void navigate({ href })} enabled={canView} />
    </Page>
  );
}

export function PluginViewPage() {
  const locale = useLocale();
  const queryClient = useQueryClient();
  const { user, isAdmin } = useSession();
  const canView = canAccessPluginViews(user, isAdmin);
  const hostLayout = useHostLayout();
  const navigate = useNavigate();
  const { pluginName, pageID } = useParams({ from: "/app/plugins/$pluginName/$pageID" });
  const locationSearchStr = useLocation().searchStr;
  const searchParams = new URLSearchParams(locationSearchStr);
  const reference = searchParams.get("reference") ?? undefined;
  const channelID = searchParams.get("channelID") ?? undefined;
  const sessionID = searchParams.get("session") ?? undefined;
  const messageID = searchParams.get("message") ?? undefined;
  const at = searchParams.get("at") ?? undefined;
  const viewMode = searchParams.get("view") ?? undefined;
  const pendingActionParam = searchParams.get("action") ?? undefined;
  const routeState = useMemo(() => extractViewRouteState(locationSearchStr), [locationSearchStr]);

  const catalogQuery = useVisiblePluginCatalog({ isAdmin, user, enabled: canView });
  const pkg = catalogQuery.data?.find((item) => item.name === pluginName);
  const page = pkg?.ui?.pages?.find((item) => item.id === pageID);
  const ownPageIDs = useMemo(() => pkg?.ui?.pages?.map((item) => item.id), [pkg?.ui?.pages]);
  const title = localizePluginTitle(page?.title ?? pluginName, page?.titles, locale);
  const entryKey = `${pluginName}/${pageID}`;
  const [pinnedOverride, setPinnedOverride] = useState<{ key: string; value: boolean } | null>(null);
  const [sidebarBusy, setSidebarBusy] = useState(false);
  const [undoBusy, setUndoBusy] = useState(false);
  const [exportBusy, setExportBusy] = useState(false);
  const pinned = pinnedOverride?.key === entryKey ? pinnedOverride.value : Boolean(page?.keepAlive);
  const sidebarPinned = Boolean(pkg && isPagePinned(pkg, pageID));
  const isBoardPage = Boolean(page?.board);

  const handleExport = async () => {
    if (exportBusy) return;
    setExportBusy(true);
    try {
      const res = await exportPluginBundle(pluginName, "json");
      if (res.warnings?.length) {
        toast.warning(`${pt("ExportWarningsTitle")}: ${res.warnings.join("; ")}`);
      } else {
        toast.success(formatMessage(pt("ExportSucceeded"), { filename: res.filename }));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setExportBusy(false);
    }
  };

  const toggleSidebarPin = async () => {
    if (!pkg || sidebarBusy) return;
    setSidebarBusy(true);
    try {
      const current = pkg.pinnedPages ?? [];
      const next = sidebarPinned ? current.filter((id) => id !== pageID) : [...current, pageID];
      await unwrap(client.PUT("/api/v1/plugins/{name}/pin", { params: { path: { name: pluginName } }, body: { pinnedPages: next } }));
      await queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSidebarBusy(false);
    }
  };

  const handleUndo = async () => {
    if (!pkg?.canUndo || undoBusy) return;
    setUndoBusy(true);
    try {
      await unwrap(client.POST("/api/v1/plugins/{name}/undo", { params: { path: { name: pluginName } } }));
      toast.success(pt("UndoSucceeded"));
      await catalogQuery.refetch();
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setUndoBusy(false);
    }
  };

  const digest = pkg?.enabled && page && !isBoardPage ? pkg.ui?.digest : undefined;
  const viewConfigQuery = useQuery({
    ...pluginViewConfigQuery(pluginName),
    enabled: canView && Boolean(digest),
  });

  const nonAdminNeedsConfig = !isAdmin && Boolean(viewConfigQuery.data?.needsConfig);

  const {
    customHeader,
    headerStatus,
    overflowActions: customOverflowActions,
    viewStatus,
    reloadToken,
    viewActionRef,
    handleStateChange,
    handleHeaderChange,
    handleReload,
    dispatchViewAction,
  } = useViewShellHeader({
    viewKey: entryKey,
    isAdmin,
    onReloadCatalog: () => catalogQuery.refetch(),
  });
  const contextRevisionRef = useRef(0);
  const prevContextKeyRef = useRef("");
  const contextKey = `${pluginName}|${pageID}|${reference ?? ""}|${channelID ?? ""}|${sessionID ?? ""}`;
  if (prevContextKeyRef.current !== contextKey) {
    prevContextKeyRef.current = contextKey;
    contextRevisionRef.current += 1;
  }
  const contextRevision = contextRevisionRef.current;

  const waitingNonAdminConfig = !isAdmin && canView && Boolean(digest) && viewConfigQuery.isLoading;
  const target = useMemo<ViewTarget | null>(
    () =>
      digest && !nonAdminNeedsConfig && !waitingNonAdminConfig
        ? { kind: "plugin", name: pluginName, entryID: pageID, sha: digest, reference }
        : null,
    [digest, nonAdminNeedsConfig, waitingNonAdminConfig, pluginName, pageID, reference],
  );

  const viewContext = useMemo(
    () => ({
      slot: "page" as const,
      locale,
      channelID,
      reference,
      sessionID,
      messageID,
      at,
      view: viewMode,
      ...(routeState.subpath ? { subpath: routeState.subpath } : {}),
      ...(routeState.params ? { params: routeState.params } : {}),
      isAdmin,
      contextRevision,
      layout: hostLayout,
      ...(viewConfigQuery.data?.config && typeof viewConfigQuery.data.config === "object"
        ? { pluginConfig: viewConfigQuery.data.config as Record<string, unknown> }
        : {}),
      ...(viewConfigQuery.data?.templates ? { pluginTemplates: viewConfigQuery.data.templates } : {}),
      ...(pkg?.permissions ? { pluginPermissions: pkg.permissions } : {}),
    }),
    [locale, channelID, reference, sessionID, messageID, at, viewMode, routeState, isAdmin, contextRevision, hostLayout, viewConfigQuery.data?.config, viewConfigQuery.data?.templates, pkg?.permissions],
  );

  useViewActionDelivery({
    actionID: pendingActionParam,
    viewStatus,
    entryKey,
    channelID,
    sessionID,
    messageID,
    actionRef: viewActionRef,
  });

  const externalError = !canView
    ? pt("ViewUnavailable")
    : catalogQuery.isError
      ? errorMessage(catalogQuery.error)
      : catalogQuery.isSuccess && !digest
        ? pt("ViewUnavailable")
        : undefined;

  const hasCustomHeaderNav = Boolean(customHeader && (customHeader.title || (customHeader.crumbs && customHeader.crumbs.length > 0)));
  const headerTitle = hasCustomHeaderNav ? (customHeader?.title || title) : title;
  const headerCrumbs: BreadcrumbSegment[] = [
    {
      label: shellText("ShellExtensions"),
      ...(isAdmin ? { onClick: () => void navigate({ to: "/settings/plugins" }) } : {}),
    },
    ...(hasCustomHeaderNav
      ? [
          {
            label: title,
            onClick: () =>
              void navigate({
                to: "/plugins/$pluginName/$pageID",
                params: { pluginName, pageID },
                search: {
                  ...(reference ? { reference } : {}),
                  ...(channelID ? { channelID } : {}),
                },
              }),
          },
          ...(customHeader?.crumbs ?? []).map((seg) => ({
            label: seg.label,
            onClick: () => dispatchViewAction({ kind: "crumb", id: seg.id }),
          })),
        ]
      : []),
  ];

  if (isBoardPage && canView) {
    return (
      <PluginBoardPage
        pluginName={pluginName}
        pageID={pageID}
        title={title}
        pkg={pkg}
        crumbs={[
          {
            label: shellText("ShellExtensions"),
            ...(isAdmin ? { onClick: () => void navigate({ to: "/settings/plugins" }) } : {}),
          },
        ]}
        navigate={(href) => void navigate({ href })}
        onRefreshCatalog={() => catalogQuery.refetch()}
      />
    );
  }

  return (
    <div data-page-content="" className="flex h-full min-h-0 flex-1 flex-col overflow-hidden">
      <PageHeader
        title={headerTitle}
        status={
          <div className="flex items-center gap-1.5">
            {headerStatus}
            {isAdmin && pkg?.canUndo && (
              <Button type="button" size="sm" variant="outline" disabled={undoBusy} onClick={() => void handleUndo()}>
                <RotateCcw className="size-3.5" aria-hidden />
                <span>{pt("UndoLastEdit")}</span>
              </Button>
            )}
            {isAdmin && page && !page.replaces && (
              <Button
                type="button"
                size="sm"
                variant={sidebarPinned ? "secondary" : "outline"}
                disabled={sidebarBusy}
                onClick={() => void toggleSidebarPin()}
              >
                {sidebarPinned ? <PinOff className="size-3.5" aria-hidden /> : <Pin className="size-3.5" aria-hidden />}
                <span>{sidebarPinned ? pt("UnpinFromSidebar") : pt("PinToSidebar")}</span>
              </Button>
            )}
          </div>
        }
        crumbs={headerCrumbs}
        more={[
          ...customOverflowActions,
          { label: pt("ReloadView"), icon: RotateCw, separatorBefore: customOverflowActions.length > 0, onClick: handleReload },
          {
            label: pinned ? pt("KeepAliveEnabled") : pt("KeepAliveToggle"),
            icon: pinned ? PinOff : Pin,
            onClick: () => setPinnedOverride({ key: entryKey, value: !pinned }),
          },
          ...(isAdmin
            ? [
                {
                  label: pt("ExportShare"),
                  icon: Download,
                  separatorBefore: true,
                  onClick: () => void handleExport(),
                },
                {
                  label: pt("ManagePlugins"),
                  icon: Puzzle,
                  onClick: () =>
                    void navigate({
                      to: "/settings/plugins/installed/$name",
                      params: { name: pluginName },
                      search: {},
                    }),
                },
              ]
            : []),
        ]}
      />
      {pkg?.viewError && (
        <div
          role="status"
          data-keep-last-good-error=""
          className="flex shrink-0 items-center gap-2 border-b bg-destructive-soft px-4 py-2 text-xs text-destructive"
        >
          <AlertCircle aria-hidden className="size-3.5 shrink-0" />
          <div className="min-w-0 flex-1">
            <span className="font-medium">{pt("BuildErrorBanner")}: </span>
            <code className="break-all font-mono text-[11px]">{pkg.viewError}</code>
          </div>
          {isAdmin && (
            <Button
              size="sm"
              variant="outline"
              className="text-foreground"
              onClick={() =>
                void navigate({
                  to: "/settings/plugins/installed/$name",
                  params: { name: pluginName },
                  search: { tab: "activity" },
                })
              }
            >
              {pt("ViewError")}
            </Button>
          )}
        </div>
      )}
      {nonAdminNeedsConfig ? (
        <div
          data-plugin-config-required="readonly"
          className="grid h-full place-items-center p-6"
        >
          <div className="grid w-full max-w-md gap-2 rounded-card border bg-card p-5 text-sm">
            <div role="status" className="flex items-start gap-2.5">
              <AlertCircle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
              <div className="grid gap-1">
                <p className="font-medium text-foreground">{pt("ConfigurationRequiredTitle")}</p>
                <p className="text-xs text-muted-foreground">{pt("ContactAdminToConfigure")}</p>
              </div>
            </div>
          </div>
        </div>
      ) : (
        <SandboxedViewRuntime
          target={target}
          zone="main"
          routeHost={PLUGIN_ROUTE_HOST}
          ownPageIDs={ownPageIDs}
          iframeTitle={formatMessage(pt("ViewTitle"), { name: pluginName })}
          hostLabel={title}
          context={viewContext}
          pinned={pinned}
          reloadToken={reloadToken}
          externalError={externalError}
          onReloadRequest={() => {
            void catalogQuery.refetch();
          }}
          onStateChange={handleStateChange}
          onHeaderChange={handleHeaderChange}
          actionRef={viewActionRef}
        />
      )}
    </div>
  );
}
