import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useParams, useSearch } from "@tanstack/react-router";
import {
  AlertCircle,
  Code2,
  Download,
  ExternalLink,
  GitFork,
  MoreHorizontal,
  RefreshCw,
  RotateCcw,
  Trash2,
} from "lucide-react";
import { useCallback, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { Page, PageHeader } from "@/components/layout/page";
import { DetailActivityTab } from "@/components/plugins/detail/detail-activity-tab";
import { DetailAutomationTab } from "@/components/plugins/detail/detail-automation-tab";
import { DetailIntroTab } from "@/components/plugins/detail/detail-intro-tab";
import {
  DetailSettingsTab,
  INITIAL_SETTINGS_DRAFT,
  type SettingsDraftState,
} from "@/components/plugins/detail/detail-settings-tab";
import { DetailSkillsTab } from "@/components/plugins/detail/detail-skills-tab";
import { DetailToolsTab } from "@/components/plugins/detail/detail-tools-tab";
import {
  DetailVersionsTab,
  type VersionSwitchRequest,
} from "@/components/plugins/detail/detail-versions-tab";
import {
  PluginApproveDialog,
  PluginArchiveUpdateDialog,
  PluginDetachBotDialog,
  PluginDetachRuleDialog,
  PluginDetachSkillDialog,
  PluginDisableBotDialog,
  PluginDisableDialog,
  PluginForkDialog,
  PluginKillJobDialog,
  PluginSwitchVersionDialog,
  PluginUninstallDialog,
} from "@/components/plugins/plugin-dialogs";
import { PluginSourceDialog } from "@/components/plugins/plugin-source-dialog";
import {
  attentionDisplay,
  PluginIconTile,
  riskHint,
  riskLabel,
  sourceAndTrackLabel,
} from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog } from "@/components/ui/dirty-leave-guard";
import { LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { useLeaveGuard } from "@/lib/leave-guard";
import {
  computePluginAttention,
  effectiveRiskLevel,
  formatRevisionLabel,
  trackInfoOf,
  updateSwitchTargetOf,
  usesDirectSourceUpdate,
  type PluginAttentionItem,
  type PluginDetail,
  type PluginJob,
  type PluginService,
} from "@/lib/plugin-helpers";
import {
  exportPluginBundle,
  localizePluginTitle,
  pluginDetailQuery,
  pluginFilesQuery,
  pluginJobsQuery,
  pluginKeys,
  pluginServicesQuery,
} from "@/lib/plugins";
import { skillKeys } from "@/lib/tools-query";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

type DetailTabKey = "intro" | "settings" | "tools" | "skills" | "automation" | "versions" | "activity";

function extractManifestErrorLocation(
  loadError: string,
  source: string,
): { line: number; col: number; label: string } | null {
  const lineColMatch = loadError.match(/plugin\.json:(\d+)(?::(\d+))?/);
  if (lineColMatch) {
    const line = Math.max(1, Number.parseInt(lineColMatch[1] ?? "1", 10));
    const col = Math.max(1, Number.parseInt(lineColMatch[2] ?? "1", 10));
    return { line, col, label: lineColMatch[2] ? `plugin.json:${line}:${col}` : `plugin.json:${line}` };
  }
  const offsetMatch = loadError.match(/\boffset\s+(\d+)\b/i);
  if (offsetMatch && source) {
    const rawOffset = Number.parseInt(offsetMatch[1] ?? "0", 10);
    const bytes = new TextEncoder().encode(source);
    const clamped = Math.max(0, Math.min(rawOffset, bytes.length));
    const prefix = new TextDecoder().decode(bytes.slice(0, clamped));
    const parts = prefix.split("\n");
    const line = parts.length;
    const col = (parts[parts.length - 1]?.length ?? 0) + 1;
    return { line, col, label: `plugin.json:${line}:${col}` };
  }
  return null;
}

export default function PluginDetailPage() {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const params = useParams({ strict: false }) as { name?: string };
  const name = params.name ?? "";
  const search = useSearch({ strict: false }) as { tab?: string; view?: string; doc?: string; at?: string; tool?: string };

  const [dirtyByPlugin, setDirtyByPlugin] = useState<Record<string, number>>({});
  const [settingsDraftByPlugin, setSettingsDraftByPlugin] = useState<Record<string, SettingsDraftState>>({});
  const dirtyConfigCount = dirtyByPlugin[name] ?? 0;
  const currentSettingsDraft = settingsDraftByPlugin[name] ?? INITIAL_SETTINGS_DRAFT;
  const [leaveOpen, setLeaveOpen] = useState(false);
  const pendingLeaveRef = useRef<((block: boolean) => void) | null>(null);
  const dirtyRef = useRef(0);
  dirtyRef.current = dirtyConfigCount;

  const setDirtyConfigCount = useCallback(
    (count: number) => {
      setDirtyByPlugin((prev) => (prev[name] === count ? prev : { ...prev, [name]: count }));
    },
    [name],
  );

  const handleSettingsDraftChange = useCallback(
    (updater: (prev: SettingsDraftState) => SettingsDraftState) => {
      setSettingsDraftByPlugin((prev) => ({
        ...prev,
        [name]: updater(prev[name] ?? INITIAL_SETTINGS_DRAFT),
      }));
    },
    [name],
  );

  const [busyAction, setBusyAction] = useState(false);
  const [sourceModalFile, setSourceModalFile] = useState<string | null>(null);
  const [approveOpen, setApproveOpen] = useState(false);
  const [disableOpen, setDisableOpen] = useState(false);
  const [uninstallOpen, setUninstallOpen] = useState(false);
  const [forkOpen, setForkOpen] = useState(false);
  const [switchReq, setSwitchReq] = useState<VersionSwitchRequest | null>(null);
  const [archiveUpdateOpen, setArchiveUpdateOpen] = useState(false);
  const [detachSkillTarget, setDetachSkillTarget] = useState<PluginDetail["skills"][number] | null>(null);
  const [detachBotTarget, setDetachBotTarget] = useState<PluginDetail["automationGroups"][number] | null>(null);
  const [detachRuleTarget, setDetachRuleTarget] = useState<PluginDetail["standaloneRules"][number] | null>(null);
  const [disableBotTarget, setDisableBotTarget] = useState<PluginDetail["automationGroups"][number] | null>(null);
  const [killJobTarget, setKillJobTarget] = useState<PluginJob | null>(null);
  const [busyServiceName, setBusyServiceName] = useState<string | null>(null);

  const detailQuery = useQuery(pluginDetailQuery(name));
  const jobsQuery = useQuery(pluginJobsQuery());
  const servicesQuery = useQuery(pluginServicesQuery());

  const detail = detailQuery.data;
  const manifestVersionKey = `${detail?.digest ?? ""}:${detail?.epoch ?? ""}`;
  const brokenManifestQuery = useQuery({
    ...pluginFilesQuery(name, "plugin.json", manifestVersionKey),
    enabled: Boolean(detail?.loadError),
  });
  const brokenSnippet = useMemo(() => {
    if (!detail?.loadError) return null;
    const source = brokenManifestQuery.data?.content ?? "";
    const loc = extractManifestErrorLocation(detail.loadError, source);
    if (!loc || !source) return loc ? { label: loc.label, lines: [] as { num: number; text: string; caret?: number }[] } : null;
    const allLines = source.split("\n");
    const start = Math.max(1, loc.line - 2);
    const end = Math.min(allLines.length, loc.line + 1);
    const lines: { num: number; text: string; caret?: number }[] = [];
    for (let num = start; num <= end; num += 1) {
      lines.push({
        num,
        text: allLines[num - 1] ?? "",
        caret: num === loc.line ? Math.max(0, loc.col - 1) : undefined,
      });
    }
    return { label: loc.label, lines };
  }, [detail?.loadError, brokenManifestQuery.data?.content]);
  const pluginJobs = useMemo(
    () => (jobsQuery.data ?? []).filter((j) => j.package === name),
    [jobsQuery.data, name],
  );
  const runningJobsCount = useMemo(
    () => pluginJobs.filter((j) => j.status === "running").length,
    [pluginJobs],
  );
  const pluginServices = useMemo(
    () => (servicesQuery.data ?? []).filter((s) => s.package === name),
    [servicesQuery.data, name],
  );
  const activeServicesCount = useMemo(
    () => pluginServices.filter((s) => s.phase === "running" || s.phase === "starting" || s.phase === "restarting").length,
    [pluginServices],
  );
  const failedServicesCount = useMemo(
    () => pluginServices.filter((s) => s.phase === "failed").length,
    [pluginServices],
  );
  const failedDesiredRunningServicesCount = useMemo(
    () => pluginServices.filter((s) => s.phase === "failed" && s.desiredState === "running").length,
    [pluginServices],
  );
  const mismatchServicesCount = useMemo(
    () => pluginServices.filter((s) => s.digestMismatch).length,
    [pluginServices],
  );

  const confirmLeave = useCallback(() => {
    if (dirtyRef.current === 0) return false;
    return new Promise<boolean>((resolve) => {
      pendingLeaveRef.current?.(true);
      pendingLeaveRef.current = resolve;
      setLeaveOpen(true);
    });
  }, []);

  const handleConfirmLeave = useCallback(() => {
    const fn = pendingLeaveRef.current;
    pendingLeaveRef.current = null;
    setLeaveOpen(false);
    setDirtyByPlugin((prev) => ({ ...prev, [name]: 0 }));
    setSettingsDraftByPlugin((prev) => {
      const next = { ...prev };
      delete next[name];
      return next;
    });
    fn?.(false);
  }, [name]);

  const handleStayOnPage = useCallback(() => {
    const fn = pendingLeaveRef.current;
    pendingLeaveRef.current = null;
    setLeaveOpen(false);
    fn?.(true);
  }, []);

  useLeaveGuard({
    shouldBlockFn: ({ next }) => {
      if (dirtyRef.current === 0) return false;
      const ownPathEncoded = `/settings/plugins/installed/${encodeURIComponent(name)}`;
      const ownPathRaw = `/settings/plugins/installed/${name}`;
      if (next.pathname === ownPathEncoded || next.pathname === ownPathRaw) {
        return false;
      }
      return confirmLeave();
    },
    shouldBlockReload: confirmLeave,
    enableBeforeUnload: () => dirtyRef.current > 0,
  });

  const invalidateAll = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: pluginKeys.detail(name) }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.all() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.jobs() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.services() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.settings() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.viewCatalogFull() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.filesPrefix(name) }),
    ]);
  };

  const handleTabChange = useCallback(
    (nextTab: string, opts?: { view?: string; at?: string; tool?: string }) => {
      void navigate({
        to: "/settings/plugins/installed/$name",
        params: { name },
        search: {
          tab: nextTab === "intro" ? undefined : nextTab,
          view: opts?.view,
          at: opts?.at,
          tool: opts?.tool,
        },
        replace: true,
      });
    },
    [navigate, name],
  );

  const handleToggleEnable = async () => {
    if (!detail || detail.loadError || busyAction) return;
    if (!detail.enabled && detail.approvalRequired) {
      setApproveOpen(true);
      return;
    }
    if (detail.enabled) {
      if (servicesQuery.isPending) return;
      const hasImpact =
        runningJobsCount > 0 ||
        activeServicesCount > 0 ||
        failedDesiredRunningServicesCount > 0 ||
        (detail.inUse?.activeBots ?? 0) > 0 ||
        (detail.inUse?.activeAutomations ?? 0) > 0 ||
        (detail.inUse?.referencingRules ?? 0) > 0 ||
        (detail.inUse?.referencingChats ?? 0) > 0;
      if (hasImpact) {
        setDisableOpen(true);
        return;
      }
    }
    setBusyAction(true);
    try {
      await unwrap(
        client.POST("/api/v1/call", {
          body: { name: "plugin.control", args: { op: detail.enabled ? "disable" : "enable", name: detail.name } },
        }),
      );
      await invalidateAll();
      toast.success(formatMessage(pt(detail.enabled ? "DisableDone" : "EnableDone"), { name: detail.name }));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyAction(false);
    }
  };

  const handleReload = async () => {
    if (!detail || busyAction) return;
    setBusyAction(true);
    try {
      await detailQuery.refetch();
      await invalidateAll();
      toast.success(formatMessage(pt("ReloadSucceeded"), { name: detail.name }));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyAction(false);
    }
  };

  const handleUndo = async () => {
    if (!detail || busyAction) return;
    setBusyAction(true);
    try {
      await unwrap(client.POST("/api/v1/plugins/{name}/undo", { params: { path: { name: detail.name } } }));
      await invalidateAll();
      toast.success(pt("UndoSucceeded"));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyAction(false);
    }
  };

  const handleCheckUpdates = async () => {
    if (!detail || busyAction) return;
    setBusyAction(true);
    try {
      const res = await unwrap<Schemas["http.PluginUpdatesResp"]>(
        client.POST("/api/v1/plugins/check-updates"),
      );
      await invalidateAll();
      const item = res.items?.[detail.name];
      if (item?.state === "available") {
        toast.success(
          formatMessage(pt("VersionsCheckSingleAvailable"), { version: formatRevisionLabel(item.revision) }),
        );
      } else if (item?.state === "error") {
        toast.error(item.message || pt("VersionsCheckSingleError"));
      } else {
        toast.success(pt("VersionsCheckSingleUpToDate"));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyAction(false);
    }
  };

  const handleExport = async () => {
    if (!detail) return;
    try {
      const res = await exportPluginBundle(detail.name, "tar.gz");
      if (res.warnings?.length) {
        toast.warning(`${pt("ExportWarningsTitle")}: ${res.warnings.join("; ")}`);
      } else {
        toast.success(formatMessage(pt("ExportSucceeded"), { filename: res.filename }));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const handleStopService = async (svc: PluginService) => {
    setBusyServiceName(svc.name);
    try {
      await unwrap(
        client.POST("/api/v1/plugins/{name}/services/{service}/stop", {
          params: { path: { name: svc.package, service: svc.name } },
        }),
      );
      await invalidateAll();
      toast.success(pt("StopServiceDone"));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyServiceName(null);
    }
  };

  const handleRestartService = async (svc: PluginService) => {
    setBusyServiceName(svc.name);
    try {
      await unwrap(
        client.POST("/api/v1/plugins/{name}/services/{service}/restart", {
          params: { path: { name: svc.package, service: svc.name } },
        }),
      );
      await invalidateAll();
      toast.success(pt("RestartServiceDone"));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyServiceName(null);
    }
  };

  const breadcrumbs = [{ label: pt("NavInstalled"), link: { to: "/settings/plugins" as const } }];

  const tabs = useMemo(() => {
    if (!detail) return [] as { key: DetailTabKey; dot?: "danger" | "warning" | "success"; dotKind?: "unsaved" | "hooks" | "services-error" | "services-mismatch" | "services-active" | "jobs" | "attn"; attn?: PluginAttentionItem }[];
    const attentionList = computePluginAttention(detail);
    const attentionForTab = (tab: DetailTabKey) => attentionList.find((a) => a.tab === tab);
    const track = trackInfoOf(detail);
    const hasHooksError = (detail.hooks ?? []).some((h) => h.failures > 0 || Boolean(h.lastError));

    const defs: { key: DetailTabKey; show: boolean }[] = [
      { key: "intro", show: true },
      { key: "settings", show: true },
      { key: "tools", show: detail.tools.length > 0 },
      { key: "skills", show: detail.skills.length > 0 },
      {
        key: "automation",
        show: detail.automationGroups.length > 0 || detail.standaloneRules.length > 0,
      },
      { key: "versions", show: track.mode !== "none" || usesDirectSourceUpdate(detail) },
      { key: "activity", show: true },
    ];

    return defs
      .filter((d) => d.show)
      .map((d) => {
        const attn = attentionForTab(d.key);
        if (d.key === "settings" && dirtyConfigCount > 0) {
          return { key: d.key, dot: "warning" as const, dotKind: "unsaved" as const };
        }
        if (d.key === "activity" && hasHooksError) {
          return { key: d.key, dot: "danger" as const, dotKind: "hooks" as const };
        }
        if (d.key === "activity" && failedServicesCount > 0) {
          return { key: d.key, dot: "danger" as const, dotKind: "services-error" as const };
        }
        if (d.key === "activity" && mismatchServicesCount > 0) {
          return { key: d.key, dot: "warning" as const, dotKind: "services-mismatch" as const };
        }
        if (attn) {
          return {
            key: d.key,
            dot: attn.tone === "danger" ? ("danger" as const) : ("warning" as const),
            dotKind: "attn" as const,
            attn,
          };
        }
        if (d.key === "activity" && activeServicesCount > 0) {
          return { key: d.key, dot: "success" as const, dotKind: "services-active" as const };
        }
        if (d.key === "activity" && runningJobsCount > 0) {
          return { key: d.key, dot: "success" as const, dotKind: "jobs" as const };
        }
        return { key: d.key };
      });
  }, [detail, dirtyConfigCount, runningJobsCount, activeServicesCount, failedServicesCount, mismatchServicesCount]);

  const tabLabel = (key: DetailTabKey): string => {
    switch (key) {
      case "intro": return pt("TabIntro");
      case "settings": return pt("TabSettings");
      case "tools": return pt("TabTools");
      case "skills": return pt("TabSkills");
      case "automation": return pt("TabAutomation");
      case "versions": return pt("TabVersions");
      case "activity": return pt("TabActivity");
    }
  };

  const activeTab: DetailTabKey = useMemo(() => {
    const requested = search.tab as DetailTabKey | undefined;
    if (requested && tabs.some((t) => t.key === requested)) return requested;
    return "intro";
  }, [search.tab, tabs]);

  const attentionList = useMemo(
    () => (detail ? computePluginAttention(detail) : []),
    [detail],
  );
  const bannerItem: PluginAttentionItem | undefined = detail?.loadError
    ? undefined
    : attentionList.find((a) => a.approve || a.tab !== activeTab);
  const bannerDisplay = bannerItem ? attentionDisplay(bannerItem) : null;

  const handleSettleBanner = (item: PluginAttentionItem) => {
    if (!detail) return;
    if (item.approve) {
      setApproveOpen(true);
      return;
    }
    if (item.kind === "update") {
      const cachedVersions = queryClient.getQueryData<Schemas["http.PluginVersionsResp"]>(
        pluginKeys.versions(detail.name),
      );
      if (usesDirectSourceUpdate(detail, cachedVersions)) {
        setArchiveUpdateOpen(true);
        return;
      }
      if (item.updateVersion) {
        const targetInfo = updateSwitchTargetOf(detail);
        setSwitchReq({
          pluginName: detail.name,
          pluginTitle: localizePluginTitle(detail.title || detail.name, detail.titles, locale),
          fromVersion: detail.version,
          target: targetInfo.target,
          targetVersion: item.updateVersion,
          targetChannel: targetInfo.targetChannel,
          canUnlockToChannel: targetInfo.canUnlockToChannel,
          preserveSource: targetInfo.preserveSource,
          sourceSpec: targetInfo.sourceSpec,
          currentPermissions: detail.permissions,
          approvalRequired: Boolean(item.updateRequiresApproval || detail.update?.approvalRequired),
          isUpgrade: true,
          defaultLock: false,
        });
        return;
      }
    }
    handleTabChange(item.tab, { at: item.at });
  };

  if (detailQuery.isPending) {
    return (
      <Page width="settings">
        <PageHeader title={name} crumbs={breadcrumbs} />
        <div className="grid gap-5">
          <Skeleton className="h-16 w-2/3" />
          <Skeleton className="h-10" />
          <Skeleton className="h-64" />
        </div>
      </Page>
    );
  }

  if (detailQuery.isError || !detail) {
    return (
      <Page width="settings">
        <PageHeader title={name} crumbs={breadcrumbs} />
        <LoadError
          resource="plugins"
          error={detailQuery.error ?? new Error("Not found")}
          onRetry={() => void detailQuery.refetch()}
        />
      </Page>
    );
  }

  const displayTitle = localizePluginTitle(detail.title || detail.name, detail.titles, locale);
  const level = effectiveRiskLevel(detail);
  const track = trackInfoOf(detail);
  const firstPage = detail.ui?.pages?.[0];
  const canOpenPage = detail.enabled && Boolean(firstPage);

  return (
    <Page width="settings">
      <PageHeader title={detail.name} crumbs={breadcrumbs} />

      <div className="grid gap-5">
        <header className="flex flex-wrap items-start gap-4">
          <PluginIconTile name={detail.name} icon={detail.icon} size="xl" />
          <div className="grid min-w-[240px] flex-1 gap-1">
            <h2
              title={displayTitle}
              className="line-clamp-2 text-xl leading-[1.35] font-semibold text-foreground wrap-anywhere"
            >
              {displayTitle}
            </h2>
            <div className="flex flex-wrap items-center gap-x-3.5 gap-y-0.5 text-sm text-muted-foreground">
              {displayTitle !== detail.name && <span className="font-mono text-xs">{detail.name}</span>}
              {detail.version && <span className="tabular">{detail.version}</span>}
              <span>{sourceAndTrackLabel(detail)}</span>
              {!detail.loadError && (
                <span
                  title={riskHint(level)}
                  className={cn(level === "elevated" && "text-warning")}
                >
                  {riskLabel(level)}
                </span>
              )}
            </div>
          </div>

          <div className="flex items-center gap-2">
            <div className="mr-2 flex items-center">
              <Switch
                checked={detail.enabled}
                disabled={Boolean(detail.loadError) || busyAction || (detail.enabled && servicesQuery.isPending)}
                aria-label={formatMessage(pt("EnablePluginLabel"), { name: detail.name })}
                onCheckedChange={() => void handleToggleEnable()}
              />
            </div>

            {canOpenPage && firstPage && (
              <Button
                size="sm"
                variant="outline"
                onClick={() =>
                  void navigate({
                    to: "/plugins/$pluginName/$pageID",
                    params: { pluginName: detail.name, pageID: firstPage.id },
                    search: {},
                  })
                }
              >
                <ExternalLink className="size-3.5" />
                {pt("OpenPage")}
              </Button>
            )}

            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon-sm" aria-label={pt("MoreActions")}>
                  <MoreHorizontal className="size-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-48">
                {detail.loadError ? (
                  <>
                    <DropdownMenuItem onSelect={() => void handleReload()}>
                      <RefreshCw /> {pt("Reload")}
                    </DropdownMenuItem>
                    <DropdownMenuItem onSelect={() => setSourceModalFile("plugin.json")}>
                      <Code2 /> {pt("ViewSource")}
                    </DropdownMenuItem>
                    {!detail.builtin && (
                      <>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem destructive onSelect={() => setUninstallOpen(true)}>
                          <Trash2 /> {pt("Uninstall")}
                        </DropdownMenuItem>
                      </>
                    )}
                  </>
                ) : (
                  <>
                    {canOpenPage && firstPage && (
                      <DropdownMenuItem
                        onSelect={() =>
                          void navigate({
                            to: "/plugins/$pluginName/$pageID",
                            params: { pluginName: detail.name, pageID: firstPage.id },
                            search: {},
                          })
                        }
                      >
                        <ExternalLink /> {pt("OpenPage")}
                      </DropdownMenuItem>
                    )}
                    {(track.mode !== "none" || usesDirectSourceUpdate(detail)) && (
                      <DropdownMenuItem onSelect={() => void handleCheckUpdates()}>
                        <RefreshCw /> {pt("CheckUpdates")}
                      </DropdownMenuItem>
                    )}
                    {detail.viewError && (
                      <DropdownMenuItem onSelect={() => void handleReload()}>
                        <RefreshCw /> {pt("Reload")}
                      </DropdownMenuItem>
                    )}
                    {detail.canUndo && (
                      <DropdownMenuItem onSelect={() => void handleUndo()}>
                        <RotateCcw /> {pt("UndoLastEdit")}
                      </DropdownMenuItem>
                    )}
                    <DropdownMenuItem onSelect={() => setSourceModalFile("plugin.json")}>
                      <Code2 /> {pt("ViewSource")}
                    </DropdownMenuItem>
                    {!detail.builtin && (
                      <DropdownMenuItem onSelect={() => setForkOpen(true)}>
                        <GitFork /> {pt("ForkPlugin")}
                      </DropdownMenuItem>
                    )}
                    <DropdownMenuItem onSelect={() => void handleExport()}>
                      <Download /> {pt("ExportPackage")}
                    </DropdownMenuItem>
                    {!detail.builtin && (
                      <>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem destructive onSelect={() => setUninstallOpen(true)}>
                          <Trash2 /> {pt("Uninstall")}
                        </DropdownMenuItem>
                      </>
                    )}
                  </>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </header>

        {bannerItem && bannerDisplay && (
          <div
            className={cn(
              "flex flex-wrap items-center gap-3 rounded-card px-3.5 py-2.5 text-sm",
              bannerItem.tone === "danger"
                ? "bg-destructive-soft text-destructive"
                : bannerItem.tone === "warn"
                  ? "bg-warning-soft text-warning"
                  : "bg-muted text-foreground",
            )}
          >
            <AlertCircle className="size-4 shrink-0" aria-hidden />
            <span className="min-w-[200px] flex-1 wrap-anywhere">
              <strong className="font-semibold">{bannerDisplay.text}</strong>
              {bannerItem.detailText && <span className="ml-2 font-normal">{bannerItem.detailText}</span>}
            </span>
            <Button
              size="sm"
              variant="outline"
              className="text-foreground"
              onClick={() => handleSettleBanner(bannerItem)}
            >
              {bannerDisplay.action}
            </Button>
          </div>
        )}

        {detail.loadError ? (
          <section role="alert" className="overflow-hidden rounded-card border border-destructive bg-card">
            <div className="flex flex-wrap items-baseline justify-between gap-2 bg-destructive-soft px-4 py-3 text-sm text-destructive">
              <span className="font-semibold wrap-anywhere">{detail.loadError}</span>
              {brokenSnippet?.label && (
                <span className="font-mono text-xs text-destructive/80">{brokenSnippet.label}</span>
              )}
            </div>
            {brokenSnippet && brokenSnippet.lines.length > 0 && (
              <pre className="overflow-x-auto border-t border-border-subtle bg-muted/40 px-4 py-3 font-mono text-xs leading-5 text-foreground">
                {brokenSnippet.lines.map((row) => (
                  <div key={row.num}>
                    <span className="mr-3 inline-block w-6 select-none text-right text-muted-foreground">
                      {row.num}
                    </span>
                    <span className="mr-3 select-none text-border">|</span>
                    <span>{row.text}</span>
                    {row.caret !== undefined && (
                      <div className="text-destructive">
                        <span className="mr-3 inline-block w-6 select-none" />
                        <span className="mr-3 select-none text-border">|</span>
                        <span>{" ".repeat(row.caret)}^</span>
                      </div>
                    )}
                  </div>
                ))}
              </pre>
            )}
            <div className="flex flex-wrap items-center gap-2 border-t border-border-subtle px-4 py-3">
              <span className="min-w-0 flex-1 font-mono text-xs text-muted-foreground wrap-anywhere">
                {detail.devDirectory || detail.source?.spec || `plugins/${detail.name}`}
              </span>
              {!detail.builtin && (
                <Button size="sm" variant="ghost" onClick={() => setUninstallOpen(true)}>
                  {pt("Uninstall")}
                </Button>
              )}
              <Button size="sm" disabled={busyAction} onClick={() => void handleReload()}>
                {pt("Reload")}
              </Button>
            </div>
          </section>
        ) : (
          <>
            <div
              role="tablist"
              aria-label={pt("DetailTabsLabel")}
              className="flex gap-1 overflow-x-auto border-b border-border"
            >
              {tabs.map((tab) => {
                const selected = tab.key === activeTab;
                const dotTitle =
                  tab.dotKind === "unsaved"
                    ? pt("UnsavedChangesDot")
                    : tab.dotKind === "hooks"
                      ? pt("HookErrorsDot")
                      : tab.dotKind === "services-error"
                        ? pt("ServiceErrorsDot")
                        : tab.dotKind === "services-mismatch"
                          ? pt("ServiceMismatchDot")
                          : tab.dotKind === "services-active"
                            ? pt("ActiveServiceDot")
                            : tab.dotKind === "jobs"
                              ? pt("RunningJobDot")
                              : tab.attn
                                ? attentionDisplay(tab.attn).text
                                : undefined;
                return (
                  <button
                    key={tab.key}
                    type="button"
                    role="tab"
                    aria-selected={selected}
                    onClick={() => handleTabChange(tab.key)}
                    className={cn(
                      "relative inline-flex h-9 shrink-0 items-center gap-1.5 px-2.5 text-sm whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      selected
                        ? "font-semibold text-foreground shadow-[inset_0_-2px_0_var(--foreground)]"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    <span>{tabLabel(tab.key)}</span>
                    {tab.dot && (
                      <span
                        title={dotTitle}
                        className={cn(
                          "size-1.5 rounded-full",
                          tab.dot === "danger"
                            ? "bg-destructive"
                            : tab.dot === "success"
                              ? "bg-success"
                              : "bg-warning",
                        )}
                      />
                    )}
                  </button>
                );
              })}
            </div>

            <div className="min-w-0">
              {activeTab === "intro" && (
                <DetailIntroTab
                  detail={detail}
                  initialDoc={search.doc}
                  onNavigateTab={handleTabChange}
                  onOpenSource={(file) => setSourceModalFile(file)}
                  onOpenTable={(nodeID) =>
                    void navigate({ href: `/workspace?${new URLSearchParams({ nodeID }).toString()}` })
                  }
                />
              )}

              {activeTab === "settings" && (
                <DetailSettingsTab
                  detail={detail}
                  scrollTarget={search.at}
                  draftState={currentSettingsDraft}
                  onDraftStateChange={handleSettingsDraftChange}
                  onDirtyChange={setDirtyConfigCount}
                />
              )}

              {activeTab === "tools" && (
                <DetailToolsTab
                  detail={detail}
                  initialTool={search.tool}
                  onOpenSource={(file) => setSourceModalFile(file)}
                  onViewLogs={() => handleTabChange("activity", { view: "logs" })}
                />
              )}

              {activeTab === "skills" && (
                <DetailSkillsTab
                  detail={detail}
                  onCopySkill={(skill) => setDetachSkillTarget(skill)}
                />
              )}

              {activeTab === "automation" && (
                <DetailAutomationTab
                  detail={detail}
                  onCopyBotGroup={(group) => setDetachBotTarget(group)}
                  onCopyStandaloneRule={(rule) => setDetachRuleTarget(rule)}
                  onRequestDisableBotGroup={(group) => setDisableBotTarget(group)}
                />
              )}

              {activeTab === "versions" && (
                <DetailVersionsTab
                  detail={detail}
                  onRequestSwitch={(req) => setSwitchReq(req)}
                  onRequestArchiveUpdate={() => setArchiveUpdateOpen(true)}
                />
              )}

              {activeTab === "activity" && (
                <DetailActivityTab
                  detail={detail}
                  initialView={search.view}
                  onOpenSource={(file) => setSourceModalFile(file)}
                  onReload={() => void handleReload()}
                  onUndo={() => void handleUndo()}
                  onRequestKillJob={(job) => setKillJobTarget(job)}
                  onStopService={(svc) => handleStopService(svc)}
                  onRestartService={(svc) => handleRestartService(svc)}
                  busyServiceName={busyServiceName}
                  reloading={busyAction}
                />
              )}
            </div>
          </>
        )}
      </div>

      <PluginSourceDialog
        open={sourceModalFile !== null}
        onOpenChange={(open) => { if (!open) setSourceModalFile(null); }}
        pluginName={detail.name}
        pluginTitle={detail.title}
        initialFile={sourceModalFile ?? "plugin.json"}
        versionKey={`${detail.digest ?? ""}:${detail.epoch ?? ""}`}
      />

      <PluginApproveDialog
        pkg={approveOpen ? detail : null}
        onClose={() => setApproveOpen(false)}
        onConfirm={async () => {
          await unwrap(
            client.POST("/api/v1/plugins/{name}/approve", {
              params: { path: { name: detail.name } },
              body: { enable: true, ...(detail.digest ? { expectedDigest: detail.digest } : {}) },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("ApproveDone"), { name: detail.name }));
        }}
      />

      <PluginDisableDialog
        pkg={disableOpen ? detail : null}
        runningJobsCount={runningJobsCount}
        activeServicesCount={activeServicesCount}
        failedServicesCount={failedDesiredRunningServicesCount}
        onClose={() => setDisableOpen(false)}
        onConfirm={async () => {
          await unwrap(
            client.POST("/api/v1/call", {
              body: { name: "plugin.control", args: { op: "disable", name: detail.name } },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("DisableDone"), { name: detail.name }));
        }}
      />

      <PluginUninstallDialog
        pkg={uninstallOpen ? detail : null}
        runningJobsCount={runningJobsCount}
        managedServicesCount={pluginServices.length}
        onClose={() => setUninstallOpen(false)}
        onSwitchToDisable={() => void handleToggleEnable()}
        onConfirm={async (deleteData) => {
          await unwrap(
            client.DELETE("/api/v1/plugins/{name}", {
              params: { path: { name: detail.name }, query: deleteData ? { deleteData: true } : undefined },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("UninstallDone"), { name: detail.name }));
          void navigate({ to: "/settings/plugins", replace: true });
        }}
      />

      <PluginForkDialog
        pluginName={forkOpen ? detail.name : null}
        onClose={() => setForkOpen(false)}
        onFork={async (newName) => {
          await unwrap(
            client.POST("/api/v1/plugins/{name}/fork", {
              params: { path: { name: detail.name } },
              body: { newName },
            }),
          );
          await invalidateAll();
          toast.success(formatMessage(pt("ForkSucceeded"), { name: newName }));
          void navigate({ to: "/settings/plugins/installed/$name", params: { name: newName }, search: {} });
        }}
      />

      <PluginSwitchVersionDialog
        request={switchReq}
        onClose={() => setSwitchReq(null)}
        onSwitched={(res) => {
          void invalidateAll();
          void queryClient.invalidateQueries({ queryKey: pluginKeys.versions(detail.name) });
          toast.success(
            formatMessage(pt("VersionsSwitchSwitchedToast"), {
              name: res.name,
              version: res.toVersion,
            }),
          );
        }}
      />

      <PluginArchiveUpdateDialog
        pkg={archiveUpdateOpen ? detail : null}
        onClose={() => setArchiveUpdateOpen(false)}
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

      <PluginDetachSkillDialog
        skill={detachSkillTarget}
        onClose={() => setDetachSkillTarget(null)}
        onConfirm={async () => {
          if (!detachSkillTarget) return;
          const fullID = detachSkillTarget.id.includes(".")
            ? detachSkillTarget.id
            : `${detail.name}.${detachSkillTarget.id}`;
          const res = await unwrap<Schemas["http.SkillDetachResp"]>(
            client.POST("/api/v1/skills/{id}/detach", { params: { path: { id: fullID } } }),
          );
          await Promise.all([
            invalidateAll(),
            queryClient.invalidateQueries({ queryKey: skillKeys.all() }),
          ]);
          toast.success(pt("DetachDoneToast"), {
            action: {
              label: pt("DetachEditAction"),
              onClick: () =>
                void navigate({
                  to: "/ai/skills",
                  search: { edit: res.skill.id },
                }),
            },
          });
        }}
      />

      <PluginDetachBotDialog
        group={detachBotTarget}
        onClose={() => setDetachBotTarget(null)}
        onForkWholePlugin={() => setForkOpen(true)}
        onConfirm={async () => {
          if (!detachBotTarget) return;
          const res = await unwrap<Schemas["http.BotDetachResp"]>(
            client.POST("/api/v1/bots/{botID}/detach", {
              params: { path: { botID: detachBotTarget.bot.id } },
            }),
          );
          await invalidateAll();
          toast.success(pt("DetachDoneToast"), {
            action: {
              label: pt("DetachEditAction"),
              onClick: () =>
                void navigate({
                  to: "/bots/$botID",
                  params: { botID: res.bot.id },
                  search: {},
                }),
            },
          });
        }}
      />

      <PluginDetachRuleDialog
        rule={detachRuleTarget}
        onClose={() => setDetachRuleTarget(null)}
        onForkWholePlugin={() => setForkOpen(true)}
        onConfirm={async () => {
          if (!detachRuleTarget) return;
          const res = await unwrap<Schemas["http.AutomationDetachResp"]>(
            client.POST("/api/v1/automations/{automationID}/detach", {
              params: { path: { automationID: detachRuleTarget.id } },
            }),
          );
          await invalidateAll();
          toast.success(pt("DetachDoneToast"), {
            action: {
              label: pt("DetachEditAction"),
              onClick: () =>
                void navigate({
                  to: "/automations/$automationID/edit",
                  params: { automationID: res.automation.id },
                }),
            },
          });
        }}
      />

      <PluginDisableBotDialog
        group={disableBotTarget}
        onClose={() => setDisableBotTarget(null)}
        onConfirm={async () => {
          if (!disableBotTarget) return;
          await unwrap(
            client.POST("/api/v1/bots/{botID}/disable", {
              params: { path: { botID: disableBotTarget.bot.id } },
            }),
          );
          await invalidateAll();
          toast.success(
            formatMessage(pt("AutoBotDisabledToast"), { name: disableBotTarget.bot.name }),
          );
        }}
      />

      <PluginKillJobDialog
        job={killJobTarget}
        onClose={() => setKillJobTarget(null)}
        onConfirm={async () => {
          if (!killJobTarget) return;
          await unwrap(
            client.POST("/api/v1/plugins/{name}/jobs/{jobID}/kill", {
              params: { path: { name: killJobTarget.package, jobID: killJobTarget.jobID } },
            }),
          );
          await invalidateAll();
          toast.success(pt("KillJobDone"));
        }}
      />

      <DirtyLeaveDialog
        open={leaveOpen}
        title={pt("SettingsLeaveTitle")}
        description={formatMessage(pt("SettingsLeaveDesc"), { name: detail.name })}
        confirmLabel={pt("SettingsLeaveConfirm")}
        cancelLabel={pt("SettingsLeaveCancel")}
        onConfirmLeave={handleConfirmLeave}
        onStay={handleStayOnPage}
      />
    </Page>
  );
}
