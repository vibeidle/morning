import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  ArrowUp,
  Code2,
  Download,
  ExternalLink,
  GitFork,
  MoreHorizontal,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Trash2,
} from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { Page, PageHeader } from "@/components/layout/page";
import {
  PluginApproveDialog,
  PluginArchiveUpdateDialog,
  PluginDisableDialog,
  PluginForkDialog,
  PluginSwitchVersionDialog,
  PluginUninstallDialog,
} from "@/components/plugins/plugin-dialogs";
import { PluginSourceDialog } from "@/components/plugins/plugin-source-dialog";
import {
  attentionDisplay,
  FilterPill,
  hostPageLabel,
  PluginIconTile,
  riskHint,
  riskLabel,
  riskWhyText,
  sourceAndTrackLabel,
  sourceDisplayLabel,
} from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Input, NativeSelect, Switch } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import {
  computePluginAttention,
  effectiveRiskLevel,
  sourceKindOf,
  trackInfoOf,
  updateSwitchTargetOf,
  usesDirectSourceUpdate,
  type PluginAttentionItem,
  type PluginPackage,
  type PluginSourceKind,
} from "@/lib/plugin-helpers";
import {
  exportPluginBundle,
  isPagePinned,
  localizePluginText,
  localizePluginTitle,
  pluginJobsQuery,
  pluginKeys,
  pluginListQuery,
  pluginServicesQuery,
} from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

type StatusFilter = "all" | "need" | "up" | "on" | "off";
type SourceFilter = "all" | PluginSourceKind;

export default function PluginsInstalledPage() {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [queryText, setQueryText] = useState("");
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all");
  const [sourceFilter, setSourceFilter] = useState<SourceFilter>("all");
  const [checkingUpdates, setCheckingUpdates] = useState(false);
  const [updatingBatch, setUpdatingBatch] = useState(false);
  const [busyPlugin, setBusyPlugin] = useState<string | null>(null);

  const [sourceModal, setSourceModal] = useState<{ name: string; title?: string; file?: string; versionKey?: string } | null>(null);
  const [approveTarget, setApproveTarget] = useState<PluginPackage | null>(null);
  const [disableTarget, setDisableTarget] = useState<PluginPackage | null>(null);
  const [uninstallTarget, setUninstallTarget] = useState<PluginPackage | null>(null);
  const [forkTarget, setForkTarget] = useState<string | null>(null);
  const [archiveUpdateTarget, setArchiveUpdateTarget] = useState<PluginPackage | null>(null);
  const [switchTarget, setSwitchTarget] = useState<{
    pluginName: string;
    pluginTitle?: string;
    fromVersion?: string;
    target: string;
    targetVersion?: string;
    targetChannel?: string;
    canUnlockToChannel?: string;
    preserveSource?: boolean;
    sourceSpec?: string;
    currentPermissions?: readonly string[];
    approvalRequired?: boolean;
    isUpgrade: boolean;
    defaultLock: boolean;
  } | null>(null);

  const listQuery = useQuery(pluginListQuery(true));
  const jobsQuery = useQuery(pluginJobsQuery());
  const servicesQuery = useQuery(pluginServicesQuery());

  const allPackages = listQuery.data ?? [];
  const allJobs = jobsQuery.data ?? [];
  const allServices = servicesQuery.data ?? [];

  const runningJobsByPlugin = useMemo(() => {
    const map = new Map<string, number>();
    for (const job of allJobs) {
      if (job.status === "running") {
        map.set(job.package, (map.get(job.package) ?? 0) + 1);
      }
    }
    return map;
  }, [allJobs]);

  const serviceCountsByPlugin = useMemo(() => {
    const active = new Map<string, number>();
    const failedDesiredRunning = new Map<string, number>();
    const total = new Map<string, number>();
    for (const svc of allServices) {
      total.set(svc.package, (total.get(svc.package) ?? 0) + 1);
      if (svc.phase === "running" || svc.phase === "starting" || svc.phase === "restarting") {
        active.set(svc.package, (active.get(svc.package) ?? 0) + 1);
      } else if (svc.phase === "failed" && svc.desiredState === "running") {
        failedDesiredRunning.set(svc.package, (failedDesiredRunning.get(svc.package) ?? 0) + 1);
      }
    }
    return { active, failedDesiredRunning, total };
  }, [allServices]);

  const invalidateAll = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: pluginKeys.all() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.jobs() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.services() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.settings() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.filesAll() }),
    ]);
  };

  const updatablePackages = useMemo(
    () => allPackages.filter((p) => p.update?.state === "available"),
    [allPackages],
  );

  const counts = useMemo(() => ({
    all: allPackages.length,
    need: allPackages.filter((p) => computePluginAttention(p).length > 0).length,
    up: updatablePackages.length,
    on: allPackages.filter((p) => p.enabled).length,
    off: allPackages.filter((p) => !p.enabled).length,
  }), [allPackages, updatablePackages]);

  const visiblePackages = useMemo(() => {
    const text = queryText.trim().toLowerCase();
    return allPackages.filter((pkg) => {
      if (statusFilter === "need" && computePluginAttention(pkg).length === 0) return false;
      if (statusFilter === "up" && pkg.update?.state !== "available") return false;
      if (statusFilter === "on" && !pkg.enabled) return false;
      if (statusFilter === "off" && pkg.enabled) return false;
      if (sourceFilter !== "all" && sourceKindOf(pkg) !== sourceFilter) return false;
      if (!text) return true;
      return [
        pkg.name,
        pkg.title ?? "",
        pkg.description ?? "",
        ...Object.values(pkg.titles ?? {}),
        ...Object.values(pkg.descriptions ?? {}),
      ].some((v) => v.toLowerCase().includes(text));
    });
  }, [allPackages, queryText, statusFilter, sourceFilter]);

  const handleCheckUpdates = async () => {
    if (checkingUpdates) return;
    setCheckingUpdates(true);
    try {
      const res = await unwrap<Schemas["http.PluginUpdatesResp"]>(
        client.POST("/api/v1/plugins/check-updates"),
      );
      await invalidateAll();
      const available = Object.values(res.items ?? {}).filter((u) => u.state === "available").length;
      toast.success(
        available > 0
          ? formatMessage(pt("VersionsCheckDoneAvailable"), { count: available })
          : pt("VersionsCheckDoneUpToDate"),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setCheckingUpdates(false);
    }
  };

  const handleBatchUpdate = async () => {
    if (updatingBatch || updatablePackages.length === 0) return;
    const quiet = updatablePackages.filter((p) => !p.update?.approvalRequired);
    const gated = updatablePackages.filter((p) => p.update?.approvalRequired);
    if (quiet.length > 0) {
      setUpdatingBatch(true);
      try {
        await unwrap(client.POST("/api/v1/plugins/update", { body: { names: quiet.map((p) => p.name) } }));
        await invalidateAll();
        toast.success(
          quiet.map((p) => p.name).join("、") + (gated.length > 0 ? "" : ""),
        );
      } catch (err) {
        toast.error(errorMessage(err));
      } finally {
        setUpdatingBatch(false);
      }
    }
    if (gated.length > 0) {
      const first = gated[0]!;
      const cachedVersions = queryClient.getQueryData<Schemas["http.PluginVersionsResp"]>(
        pluginKeys.versions(first.name),
      );
      if (usesDirectSourceUpdate(first, cachedVersions)) {
        setArchiveUpdateTarget(first);
      } else {
        const targetInfo = updateSwitchTargetOf(first);
        setSwitchTarget({
          pluginName: first.name,
          pluginTitle: localizePluginTitle(first.title || first.name, first.titles, locale),
          fromVersion: first.version,
          target: targetInfo.target,
          targetVersion: first.update?.revision,
          targetChannel: targetInfo.targetChannel,
          canUnlockToChannel: targetInfo.canUnlockToChannel,
          preserveSource: targetInfo.preserveSource,
          sourceSpec: targetInfo.sourceSpec,
          currentPermissions: first.permissions,
          approvalRequired: Boolean(first.update?.approvalRequired),
          isUpgrade: true,
          defaultLock: false,
        });
      }
    }
  };

  const handleToggleEnable = async (pkg: PluginPackage) => {
    if (pkg.loadError || busyPlugin === pkg.name) return;
    if (!pkg.enabled && pkg.approvalRequired) {
      setApproveTarget(pkg);
      return;
    }
    if (pkg.enabled) {
      if (servicesQuery.isPending) return;
      const running = runningJobsByPlugin.get(pkg.name) ?? 0;
      const activeServices = serviceCountsByPlugin.active.get(pkg.name) ?? 0;
      const failedServices = serviceCountsByPlugin.failedDesiredRunning.get(pkg.name) ?? 0;
      const inUse = pkg.inUse;
      const hasImpact =
        running > 0 ||
        activeServices > 0 ||
        failedServices > 0 ||
        (inUse?.activeBots ?? 0) > 0 ||
        (inUse?.activeAutomations ?? 0) > 0 ||
        (inUse?.referencingRules ?? 0) > 0 ||
        (inUse?.referencingChats ?? 0) > 0;
      if (hasImpact) {
        setDisableTarget(pkg);
        return;
      }
    }
    setBusyPlugin(pkg.name);
    try {
      await unwrap(
        client.POST("/api/v1/call", {
          body: { name: "plugin.control", args: { op: pkg.enabled ? "disable" : "enable", name: pkg.name } },
        }),
      );
      await invalidateAll();
      toast.success(formatMessage(pt(pkg.enabled ? "DisableDone" : "EnableDone"), { name: pkg.name }));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlugin(null);
    }
  };

  const handleTogglePin = async (pkg: PluginPackage, pageID: string, pageTitle: string) => {
    if (!pkg.enabled || busyPlugin === pkg.name) return;
    const pinned = isPagePinned(pkg, pageID);
    const current = pkg.pinnedPages ?? [];
    const next = pinned ? current.filter((id) => id !== pageID) : [...current, pageID];
    setBusyPlugin(pkg.name);
    try {
      await unwrap(
        client.PUT("/api/v1/plugins/{name}/pin", {
          params: { path: { name: pkg.name } },
          body: { pinnedPages: next },
        }),
      );
      await invalidateAll();
      toast.success(formatMessage(pt(pinned ? "SettingsUnpinnedToast" : "SettingsPinnedToast"), { name: pageTitle }));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlugin(null);
    }
  };

  const handleReload = async (pkg: PluginPackage) => {
    setBusyPlugin(pkg.name);
    try {
      await unwrap(client.GET("/api/v1/plugins/{name}", { params: { path: { name: pkg.name } } }));
      await invalidateAll();
      toast.success(formatMessage(pt("ReloadSucceeded"), { name: pkg.name }));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlugin(null);
    }
  };

  const handleUndo = async (pkg: PluginPackage) => {
    setBusyPlugin(pkg.name);
    try {
      await unwrap(client.POST("/api/v1/plugins/{name}/undo", { params: { path: { name: pkg.name } } }));
      await invalidateAll();
      toast.success(pt("UndoSucceeded"));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlugin(null);
    }
  };

  const handleExport = async (pkg: PluginPackage) => {
    try {
      const res = await exportPluginBundle(pkg.name, "tar.gz");
      if (res.warnings?.length) {
        toast.warning(`${pt("ExportWarningsTitle")}: ${res.warnings.join("; ")}`);
      } else {
        toast.success(formatMessage(pt("ExportSucceeded"), { filename: res.filename }));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const handleSettleAttention = (pkg: PluginPackage, item: PluginAttentionItem) => {
    if (item.approve) {
      setApproveTarget(pkg);
      return;
    }
    if (item.kind === "update") {
      const cachedVersions = queryClient.getQueryData<Schemas["http.PluginVersionsResp"]>(
        pluginKeys.versions(pkg.name),
      );
      if (usesDirectSourceUpdate(pkg, cachedVersions)) {
        setArchiveUpdateTarget(pkg);
        return;
      }
      if (item.updateVersion) {
        const targetInfo = updateSwitchTargetOf(pkg);
        setSwitchTarget({
          pluginName: pkg.name,
          pluginTitle: localizePluginTitle(pkg.title || pkg.name, pkg.titles, locale),
          fromVersion: pkg.version,
          target: targetInfo.target,
          targetVersion: item.updateVersion,
          targetChannel: targetInfo.targetChannel,
          canUnlockToChannel: targetInfo.canUnlockToChannel,
          preserveSource: targetInfo.preserveSource,
          sourceSpec: targetInfo.sourceSpec,
          currentPermissions: pkg.permissions,
          approvalRequired: Boolean(item.updateRequiresApproval || pkg.update?.approvalRequired),
          isUpgrade: true,
          defaultLock: false,
        });
        return;
      }
    }
    void navigate({
      to: "/settings/plugins/installed/$name",
      params: { name: pkg.name },
      search: {
        tab: item.tab,
        ...(item.at ? { at: item.at } : {}),
      },
    });
  };

  return (
    <Page width="settings">
      <PageHeader title={pt("NavInstalled")} />

      <div className="grid gap-4">
        <div className="grid gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative min-w-[220px] flex-1 max-w-[360px]">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-faint" aria-hidden />
              <Input
                type="search"
                aria-label={pt("SearchPlaceholder")}
                placeholder={pt("SearchPlaceholder")}
                value={queryText}
                onChange={(e) => setQueryText(e.target.value)}
                className="pl-8 text-sm"
              />
            </div>

            <span className="flex-1" />

            <Button
              size="sm"
              variant="outline"
              disabled={checkingUpdates}
              onClick={() => void handleCheckUpdates()}
            >
              <RefreshCw className={cn("size-3.5", checkingUpdates && "animate-spin")} />
              {checkingUpdates ? pt("CheckingUpdates") : pt("CheckUpdates")}
            </Button>

            {updatablePackages.length > 0 && (
              <Button
                size="sm"
                variant="outline"
                disabled={updatingBatch}
                onClick={() => void handleBatchUpdate()}
              >
                <ArrowUp className="size-3.5" />
                {formatMessage(pt("UpdateCount"), { count: updatablePackages.length })}
              </Button>
            )}

            <Button
              size="sm"
              onClick={() => void navigate({ to: "/settings/plugins/discover" })}
            >
              <Plus className="size-3.5" />
              {pt("InstallPlugin")}
            </Button>
          </div>

          <div className="flex flex-wrap items-center gap-1" role="group" aria-label={pt("All")}>
            <FilterPill active={statusFilter === "all"} count={counts.all} onClick={() => setStatusFilter("all")}>
              {pt("All")}
            </FilterPill>
            <FilterPill active={statusFilter === "need"} count={counts.need} onClick={() => setStatusFilter("need")}>
              {pt("NeedsAttention")}
            </FilterPill>
            <FilterPill active={statusFilter === "up"} count={counts.up} onClick={() => setStatusFilter("up")}>
              {pt("Updates")}
            </FilterPill>
            <FilterPill active={statusFilter === "on"} count={counts.on} onClick={() => setStatusFilter("on")}>
              {pt("Enabled")}
            </FilterPill>
            <FilterPill active={statusFilter === "off"} count={counts.off} onClick={() => setStatusFilter("off")}>
              {pt("Disabled")}
            </FilterPill>

            <span className="flex-1" />

            <NativeSelect
              aria-label={pt("SourceFilter")}
              value={sourceFilter}
              onChange={(e) => setSourceFilter(e.target.value as SourceFilter)}
              className="h-7 w-auto min-w-[116px] text-xs"
            >
              <option value="all">{pt("AllSources")}</option>
              <option value="https">{pt("OriginHttps")}</option>
              <option value="github">{pt("OriginGitHub")}</option>
              <option value="npm">{pt("OriginNpm")}</option>
              <option value="local">{pt("OriginLocal")}</option>
              <option value="dev">{pt("OriginDev")}</option>
              <option value="builtin">{pt("OriginBuiltin")}</option>
            </NativeSelect>
          </div>
        </div>

        {listQuery.isPending ? (
          <div className="grid gap-2">
            <Skeleton className="h-14" />
            <Skeleton className="h-14" />
            <Skeleton className="h-14" />
          </div>
        ) : listQuery.isError ? (
          <LoadError resource="plugins" error={listQuery.error} onRetry={() => void listQuery.refetch()} />
        ) : visiblePackages.length === 0 ? (
          <div className="grid justify-items-center gap-2.5 py-12 text-center">
            <span className="text-sm font-medium text-foreground">{pt("NoMatchingPlugins")}</span>
            {(queryText || statusFilter !== "all" || sourceFilter !== "all") && (
              <Button
                size="sm"
                variant="outline"
                onClick={() => {
                  setQueryText("");
                  setStatusFilter("all");
                  setSourceFilter("all");
                }}
              >
                {pt("ClearFilters")}
              </Button>
            )}
          </div>
        ) : (
          <div className="relative overflow-x-auto">
            <table className="w-full min-w-[720px] table-fixed border-separate border-spacing-0 text-sm">
              <thead>
                <tr>
                  <th scope="col" className="h-8 w-[36%] border-b border-border px-2.5 pl-2 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColPlugin")}
                  </th>
                  <th scope="col" className="h-8 w-[14%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColVersionSource")}
                  </th>
                  <th scope="col" className="h-8 w-[13%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColRisk")}
                  </th>
                  <th scope="col" className="h-8 w-[17%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColStatus")}
                  </th>
                  <th scope="col" className="h-8 w-[10%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColPrimaryMenu")}
                  </th>
                  <th scope="col" className="h-8 w-[6%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColEnabled")}
                  </th>
                  <th scope="col" className="h-8 w-[4%] border-b border-border px-2 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    <span className="sr-only">{pt("ColMore")}</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {visiblePackages.map((pkg) => {
                  const displayTitle = localizePluginTitle(pkg.title || pkg.name, pkg.titles, locale);
                  const displayDescription = localizePluginText(pkg.description, pkg.descriptions, locale);
                  const attention = computePluginAttention(pkg);
                  const next = attention[0];
                  const nextText = next ? attentionDisplay(next) : null;
                  const level = effectiveRiskLevel(pkg);
                  const why = riskWhyText(pkg);
                  const track = trackInfoOf(pkg);
                  const runningJobs = runningJobsByPlugin.get(pkg.name) ?? 0;
                  const standalonePage = pkg.ui?.pages?.find((p) => !p.replaces);
                  const replacingPage = pkg.ui?.pages?.find((p) => Boolean(p.replaces));
                  const dimmed = !pkg.enabled && !pkg.approvalRequired && !pkg.loadError;
                  const pinned = standalonePage ? isPagePinned(pkg, standalonePage.id) : false;
                  const firstPage = pkg.ui?.pages?.[0];
                  const calmStatus = !pkg.enabled
                    ? pkg.approvedBy
                      ? pt("StatusDisabled")
                      : pt("StatusNotEnabled")
                    : track.mode === "none" && !usesDirectSourceUpdate(pkg)
                      ? ""
                      : track.mode === "pinned"
                        ? pt("StatusPinned")
                        : pt("StatusUpToDate");

                  return (
                    <tr key={pkg.name} className="group hover:bg-hover/80">
                      <td className="border-b border-border-subtle py-3 pr-2.5 pl-2 align-middle first:rounded-l-control">
                        <div className={cn("flex min-w-0 items-center gap-3", dimmed && "opacity-50")}>
                          <PluginIconTile name={pkg.name} icon={pkg.icon} size="md" />
                          <div className="grid min-w-0 flex-1">
                            <button
                              type="button"
                              title={displayTitle}
                              onClick={() =>
                                void navigate({
                                  to: "/settings/plugins/installed/$name",
                                  params: { name: pkg.name },
                                  search: {},
                                })
                              }
                              className="block max-w-full truncate text-left text-sm font-medium text-foreground hover:underline underline-offset-3 outline-none focus-visible:ring-2 focus-visible:ring-ring rounded"
                            >
                              {displayTitle}
                            </button>
                            {displayDescription && (
                              <span title={displayDescription} className="truncate text-xs text-muted-foreground">
                                {displayDescription}
                              </span>
                            )}
                          </div>
                        </div>
                      </td>

                      <td className="border-b border-border-subtle px-2.5 py-3 align-middle">
                        <div className={cn("min-w-0", dimmed && "opacity-50")}>
                          {pkg.version ? (
                            <>
                              <div className="tabular text-sm text-foreground">{pkg.version}</div>
                              <div
                                title={pkg.source?.spec || pkg.devDirectory}
                                className="truncate text-xs text-muted-foreground"
                              >
                                {sourceAndTrackLabel(pkg)}
                              </div>
                            </>
                          ) : (
                            <Badge
                              tone="neutral"
                              title={pkg.devDirectory || pkg.source?.spec}
                              className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal"
                            >
                              {sourceDisplayLabel(pkg)}
                            </Badge>
                          )}
                        </div>
                      </td>

                      <td className="border-b border-border-subtle px-2.5 py-3 align-middle">
                        {!pkg.loadError && (
                          <div className={cn("min-w-0", dimmed && "opacity-50")}>
                            <div title={riskHint(level)} className="truncate text-sm text-foreground">
                              {riskLabel(level)}
                            </div>
                            {why && (
                              <div
                                className={cn(
                                  "truncate text-xs",
                                  level === "elevated" ? "text-warning" : "text-muted-foreground",
                                )}
                              >
                                {why}
                              </div>
                            )}
                          </div>
                        )}
                      </td>

                      <td className="border-b border-border-subtle px-2.5 py-3 align-middle">
                        {next && nextText ? (
                          <div className="grid justify-items-start gap-0.5">
                            <span
                              className={cn(
                                "text-sm",
                                next.tone === "danger"
                                  ? "text-destructive"
                                  : next.tone === "warn"
                                    ? "text-warning"
                                    : "text-foreground",
                              )}
                            >
                              {nextText.text}
                            </span>
                            <button
                              type="button"
                              onClick={() => handleSettleAttention(pkg, next)}
                              className="text-xs text-foreground underline decoration-input underline-offset-3 hover:decoration-current"
                            >
                              {nextText.action}
                            </button>
                          </div>
                        ) : (
                          <span className="text-sm text-muted-foreground">{calmStatus}</span>
                        )}
                        {runningJobs > 0 && (
                          <button
                            type="button"
                            onClick={() =>
                              void navigate({
                                to: "/settings/plugins/installed/$name",
                                params: { name: pkg.name },
                                search: { tab: "activity", view: "jobs" },
                              })
                            }
                            className="mt-1 inline-flex items-center gap-1.5 text-xs text-muted-foreground hover:text-foreground"
                          >
                            <span className="size-1.5 animate-pulse rounded-full bg-success" aria-hidden />
                            <span>{formatMessage(pt("RunningJobsCount"), { count: runningJobs })}</span>
                          </button>
                        )}
                      </td>

                      <td className="border-b border-border-subtle px-2.5 py-3 align-middle">
                        {standalonePage ? (
                          <Switch
                            checked={pinned}
                            disabled={!pkg.enabled || busyPlugin === pkg.name}
                            aria-label={formatMessage(pt("ShowInPrimaryMenuLabel"), { name: pkg.name })}
                            onCheckedChange={() =>
                              void handleTogglePin(
                                pkg,
                                standalonePage.id,
                                localizePluginTitle(standalonePage.title, standalonePage.titles, locale),
                              )
                            }
                          />
                        ) : replacingPage?.replaces ? (
                          <span className="text-xs text-muted-foreground">
                            {formatMessage(pt("ReplacesTargetShort"), { target: hostPageLabel(replacingPage.replaces) })}
                          </span>
                        ) : null}
                      </td>

                      <td className="border-b border-border-subtle px-2.5 py-3 align-middle">
                        <Switch
                          checked={pkg.enabled}
                          disabled={Boolean(pkg.loadError) || busyPlugin === pkg.name || (pkg.enabled && servicesQuery.isPending)}
                          aria-label={formatMessage(pt("EnablePluginLabel"), { name: pkg.name })}
                          onCheckedChange={() => void handleToggleEnable(pkg)}
                        />
                      </td>

                      <td className="border-b border-border-subtle px-1 py-3 align-middle last:rounded-r-control">
                        <DropdownMenu>
                          <DropdownMenuTrigger asChild>
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              aria-label={formatMessage(pt("MoreActionsFor"), { name: pkg.name })}
                            >
                              <MoreHorizontal className="size-4" />
                            </Button>
                          </DropdownMenuTrigger>
                          <DropdownMenuContent align="end" className="w-48">
                            {pkg.loadError ? (
                              <>
                                <DropdownMenuItem onSelect={() => void handleReload(pkg)}>
                                  <RefreshCw /> {pt("Reload")}
                                </DropdownMenuItem>
                                <DropdownMenuItem onSelect={() => setSourceModal({ name: pkg.name, title: displayTitle, versionKey: `${pkg.digest ?? ""}:${pkg.epoch ?? ""}` })}>
                                  <Code2 /> {pt("ViewSource")}
                                </DropdownMenuItem>
                                {!pkg.builtin && (
                                  <>
                                    <DropdownMenuSeparator />
                                    <DropdownMenuItem destructive onSelect={() => setUninstallTarget(pkg)}>
                                      <Trash2 /> {pt("Uninstall")}
                                    </DropdownMenuItem>
                                  </>
                                )}
                              </>
                            ) : (
                              <>
                                {pkg.enabled && firstPage && (
                                  <DropdownMenuItem
                                    onSelect={() =>
                                      void navigate({
                                        to: "/plugins/$pluginName/$pageID",
                                        params: { pluginName: pkg.name, pageID: firstPage.id },
                                        search: {},
                                      })
                                    }
                                  >
                                    <ExternalLink /> {pt("OpenPage")}
                                  </DropdownMenuItem>
                                )}
                                {(track.mode !== "none" || usesDirectSourceUpdate(pkg)) && (
                                  <DropdownMenuItem onSelect={() => void handleCheckUpdates()}>
                                    <RefreshCw /> {pt("CheckUpdates")}
                                  </DropdownMenuItem>
                                )}
                                {pkg.viewError && (
                                  <DropdownMenuItem onSelect={() => void handleReload(pkg)}>
                                    <RefreshCw /> {pt("Reload")}
                                  </DropdownMenuItem>
                                )}
                                {pkg.canUndo && (
                                  <DropdownMenuItem onSelect={() => void handleUndo(pkg)}>
                                    <RotateCcw /> {pt("UndoLastEdit")}
                                  </DropdownMenuItem>
                                )}
                                <DropdownMenuItem onSelect={() => setSourceModal({ name: pkg.name, title: displayTitle, versionKey: `${pkg.digest ?? ""}:${pkg.epoch ?? ""}` })}>
                                  <Code2 /> {pt("ViewSource")}
                                </DropdownMenuItem>
                                {!pkg.builtin && (
                                  <DropdownMenuItem onSelect={() => setForkTarget(pkg.name)}>
                                    <GitFork /> {pt("ForkPlugin")}
                                  </DropdownMenuItem>
                                )}
                                <DropdownMenuItem onSelect={() => void handleExport(pkg)}>
                                  <Download /> {pt("ExportPackage")}
                                </DropdownMenuItem>
                                {!pkg.builtin && (
                                  <>
                                    <DropdownMenuSeparator />
                                    <DropdownMenuItem destructive onSelect={() => setUninstallTarget(pkg)}>
                                      <Trash2 /> {pt("Uninstall")}
                                    </DropdownMenuItem>
                                  </>
                                )}
                              </>
                            )}
                          </DropdownMenuContent>
                        </DropdownMenu>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <PluginSourceDialog
        open={sourceModal !== null}
        onOpenChange={(open) => { if (!open) setSourceModal(null); }}
        pluginName={sourceModal?.name ?? ""}
        pluginTitle={sourceModal?.title}
        initialFile={sourceModal?.file}
        versionKey={sourceModal?.versionKey}
      />

      <PluginApproveDialog
        pkg={approveTarget}
        onClose={() => setApproveTarget(null)}
        onViewDetail={
          approveTarget
            ? () =>
                void navigate({
                  to: "/settings/plugins/installed/$name",
                  params: { name: approveTarget.name },
                  search: {},
                })
            : undefined
        }
        onConfirm={async () => {
          if (!approveTarget) return;
          await unwrap(
            client.POST("/api/v1/plugins/{name}/approve", {
              params: { path: { name: approveTarget.name } },
              body: { enable: true, ...(approveTarget.digest ? { expectedDigest: approveTarget.digest } : {}) },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("ApproveDone"), { name: approveTarget.name }));
        }}
      />

      <PluginDisableDialog
        pkg={disableTarget}
        runningJobsCount={disableTarget ? runningJobsByPlugin.get(disableTarget.name) ?? 0 : 0}
        activeServicesCount={disableTarget ? serviceCountsByPlugin.active.get(disableTarget.name) ?? 0 : 0}
        failedServicesCount={disableTarget ? serviceCountsByPlugin.failedDesiredRunning.get(disableTarget.name) ?? 0 : 0}
        onClose={() => setDisableTarget(null)}
        onConfirm={async () => {
          if (!disableTarget) return;
          await unwrap(
            client.POST("/api/v1/call", {
              body: { name: "plugin.control", args: { op: "disable", name: disableTarget.name } },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("DisableDone"), { name: disableTarget.name }));
        }}
      />

      <PluginUninstallDialog
        pkg={uninstallTarget}
        runningJobsCount={uninstallTarget ? runningJobsByPlugin.get(uninstallTarget.name) ?? 0 : 0}
        managedServicesCount={uninstallTarget ? serviceCountsByPlugin.total.get(uninstallTarget.name) ?? 0 : 0}
        onClose={() => setUninstallTarget(null)}
        onSwitchToDisable={
          uninstallTarget
            ? () => {
                const target = uninstallTarget;
                void handleToggleEnable(target);
              }
            : undefined
        }
        onConfirm={async (deleteData) => {
          if (!uninstallTarget) return;
          await unwrap(
            client.DELETE("/api/v1/plugins/{name}", {
              params: { path: { name: uninstallTarget.name }, query: deleteData ? { deleteData: true } : undefined },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("UninstallDone"), { name: uninstallTarget.name }));
        }}
      />

      <PluginForkDialog
        pluginName={forkTarget}
        onClose={() => setForkTarget(null)}
        onFork={async (newName) => {
          if (!forkTarget) return;
          await unwrap(
            client.POST("/api/v1/plugins/{name}/fork", {
              params: { path: { name: forkTarget } },
              body: { newName },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("ForkSucceeded"), { name: newName }));
          void navigate({ to: "/settings/plugins/installed/$name", params: { name: newName }, search: {} });
        }}
      />

      <PluginSwitchVersionDialog
        request={switchTarget}
        onClose={() => setSwitchTarget(null)}
        onSwitched={(res) => {
          void invalidateAll();
          toast.success(
            formatMessage(pt("VersionsSwitchSwitchedToast"), {
              name: res.name,
              version: res.toVersion,
            }),
          );
        }}
      />

      <PluginArchiveUpdateDialog
        pkg={archiveUpdateTarget}
        onClose={() => setArchiveUpdateTarget(null)}
        onUpdated={(pkgName, nextVersion) => {
          void invalidateAll();
          toast.success(
            formatMessage(pt("VersionsSwitchSwitchedToast"), {
              name: pkgName,
              version: nextVersion,
            }),
          );
        }}
      />
    </Page>
  );
}
