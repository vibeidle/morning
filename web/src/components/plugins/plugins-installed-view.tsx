import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  AlertCircle,
  AlertTriangle,
  ArrowUp,
  Plus,
  RefreshCw,
  Search,
} from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { Page, PageHeader } from "@/components/layout/page";
import {
  PluginApproveDialog,
  PluginArchiveUpdateDialog,
  PluginDisableDialog,
  PluginSwitchVersionDialog,
} from "@/components/plugins/plugin-dialogs";
import {
  FilterPill,
  PluginIconTile,
  sourceAndTrackLabel,
  sourceDisplayLabel,
} from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Input, NativeSelect, Switch } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import {
  computePluginAttention,
  formatRevisionLabel,
  sourceKindOf,
  updateSwitchTargetOf,
  usesDirectSourceUpdate,
  type PluginPackage,
  type PluginSourceKind,
} from "@/lib/plugin-helpers";
import {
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

function blockingInlineHint(
  pkg: PluginPackage,
): { tone: "danger" | "warn"; text: string; action: "detail" | "approve" | "settings" } | null {
  if (pkg.loadError) {
    return { tone: "danger", text: pt("StatusLoadFailed"), action: "detail" };
  }
  if (pkg.approvalRequired) {
    return { tone: "warn", text: pt("StatusPendingApproval"), action: "approve" };
  }
  if (pkg.needsConfig) {
    return { tone: "warn", text: pt("StatusMissingConfig"), action: "settings" };
  }
  return null;
}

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

  const [approveTarget, setApproveTarget] = useState<PluginPackage | null>(null);
  const [disableTarget, setDisableTarget] = useState<PluginPackage | null>(null);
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

  const openUpdateFlow = (pkg: PluginPackage) => {
    const cachedVersions = queryClient.getQueryData<Schemas["http.PluginVersionsResp"]>(
      pluginKeys.versions(pkg.name),
    );
    if (usesDirectSourceUpdate(pkg, cachedVersions)) {
      setArchiveUpdateTarget(pkg);
      return;
    }
    const targetInfo = updateSwitchTargetOf(pkg);
    setSwitchTarget({
      pluginName: pkg.name,
      pluginTitle: localizePluginTitle(pkg.title || pkg.name, pkg.titles, locale),
      fromVersion: pkg.version,
      target: targetInfo.target,
      targetVersion: pkg.update?.revision,
      targetChannel: targetInfo.targetChannel,
      canUnlockToChannel: targetInfo.canUnlockToChannel,
      preserveSource: targetInfo.preserveSource,
      sourceSpec: targetInfo.sourceSpec,
      currentPermissions: pkg.permissions,
      approvalRequired: Boolean(pkg.update?.approvalRequired),
      isUpgrade: true,
      defaultLock: false,
    });
  };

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
        toast.success(quiet.map((p) => p.name).join("、"));
      } catch (err) {
        toast.error(errorMessage(err));
      } finally {
        setUpdatingBatch(false);
      }
    }
    if (gated.length > 0) {
      openUpdateFlow(gated[0]!);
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
            <table className="w-full min-w-[560px] table-fixed border-separate border-spacing-0 text-sm">
              <thead>
                <tr>
                  <th scope="col" className="h-8 w-[46%] border-b border-border px-2.5 pl-2 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColName")}
                  </th>
                  <th scope="col" className="h-8 w-[30%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColVersionSource")}
                  </th>
                  <th scope="col" className="h-8 w-[10%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColEnabled")}
                  </th>
                  <th scope="col" className="h-8 w-[14%] border-b border-border px-2.5 pr-2 text-right text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("ColSettings")}
                  </th>
                </tr>
              </thead>
              <tbody>
                {visiblePackages.map((pkg) => {
                  const displayTitle = localizePluginTitle(pkg.title || pkg.name, pkg.titles, locale);
                  const hint = blockingInlineHint(pkg);
                  const hasUpdate = pkg.update?.state === "available";
                  const updateLabel = hasUpdate
                    ? formatMessage(pt("StatusUpdateAvailable"), {
                        version: formatRevisionLabel(pkg.update?.revision),
                      }).trim()
                    : "";
                  const sourceText =
                    sourceKindOf(pkg) === "dev" && pkg.devDirectory
                      ? `${sourceDisplayLabel(pkg)} · ${pkg.devDirectory}`
                      : sourceAndTrackLabel(pkg);

                  return (
                    <tr key={pkg.name} className="group hover:bg-hover/80">
                      <td className="border-b border-border-subtle py-2.5 pr-2.5 pl-2 align-middle first:rounded-l-control">
                        <div className="flex min-w-0 items-center gap-3">
                          <PluginIconTile name={pkg.name} icon={pkg.icon} size="md" />
                          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2.5 gap-y-0.5">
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
                              className="max-w-full truncate text-left text-sm font-medium text-foreground hover:underline underline-offset-3 outline-none focus-visible:ring-2 focus-visible:ring-ring rounded"
                            >
                              {displayTitle}
                            </button>
                            {hint && (
                              <button
                                type="button"
                                onClick={() => {
                                  if (hint.action === "approve") {
                                    setApproveTarget(pkg);
                                  } else {
                                    void navigate({
                                      to: "/settings/plugins/installed/$name",
                                      params: { name: pkg.name },
                                      search: hint.action === "settings" ? { tab: "settings" } : {},
                                    });
                                  }
                                }}
                                className={cn(
                                  "inline-flex shrink-0 items-center gap-1 text-xs whitespace-nowrap hover:underline underline-offset-3 outline-none focus-visible:ring-2 focus-visible:ring-ring rounded",
                                  hint.tone === "danger" ? "text-destructive" : "text-warning",
                                )}
                              >
                                {hint.tone === "danger" ? (
                                  <AlertCircle className="size-3 shrink-0" aria-hidden />
                                ) : (
                                  <AlertTriangle className="size-3 shrink-0" aria-hidden />
                                )}
                                <span>{hint.text}</span>
                              </button>
                            )}
                          </div>
                        </div>
                      </td>

                      <td className="border-b border-border-subtle px-2.5 py-2.5 align-middle">
                        <div className="grid min-w-0 gap-0.5">
                          {pkg.version ? (
                            <>
                              <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
                                <span className="tabular text-sm text-foreground">{pkg.version}</span>
                                {hasUpdate && (
                                  <button
                                    type="button"
                                    onClick={() => openUpdateFlow(pkg)}
                                    className="text-xs font-medium whitespace-nowrap text-foreground underline decoration-input underline-offset-3 hover:decoration-current outline-none focus-visible:ring-2 focus-visible:ring-ring rounded"
                                  >
                                    {updateLabel || pt("Update")}
                                  </button>
                                )}
                              </div>
                              <div
                                title={pkg.source?.spec || pkg.devDirectory}
                                className="truncate text-xs text-muted-foreground"
                              >
                                {sourceText}
                              </div>
                            </>
                          ) : (
                            <div className="flex flex-wrap items-center gap-2">
                              <Badge
                                tone="neutral"
                                title={pkg.devDirectory || pkg.source?.spec}
                                className="w-fit rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal"
                              >
                                {sourceDisplayLabel(pkg)}
                              </Badge>
                              {hasUpdate && (
                                <button
                                  type="button"
                                  onClick={() => openUpdateFlow(pkg)}
                                  className="text-xs font-medium whitespace-nowrap text-foreground underline decoration-input underline-offset-3 hover:decoration-current outline-none focus-visible:ring-2 focus-visible:ring-ring rounded"
                                >
                                  {updateLabel || pt("Update")}
                                </button>
                              )}
                            </div>
                          )}
                        </div>
                      </td>

                      <td className="border-b border-border-subtle px-2.5 py-2.5 align-middle">
                        <Switch
                          checked={pkg.enabled}
                          disabled={Boolean(pkg.loadError) || busyPlugin === pkg.name || (pkg.enabled && servicesQuery.isPending)}
                          aria-label={formatMessage(pt("EnablePluginLabel"), { name: pkg.name })}
                          onCheckedChange={() => void handleToggleEnable(pkg)}
                        />
                      </td>

                      <td className="border-b border-border-subtle py-2.5 pr-2 pl-2.5 text-right align-middle last:rounded-r-control">
                        <Button
                          size="sm"
                          variant="outline"
                          onClick={() =>
                            void navigate({
                              to: "/settings/plugins/installed/$name",
                              params: { name: pkg.name },
                              search: {},
                            })
                          }
                        >
                          {pt("ColSettings")}
                        </Button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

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
