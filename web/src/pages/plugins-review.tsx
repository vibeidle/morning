import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import {
  AlertTriangle,
  BookOpen,
  Bot,
  Check,
  ChevronsUpDown,
  Info,
  LayoutDashboard,
  ListChecks,
  MoreHorizontal,
  PanelRight,
  Route,
  Table2,
  Wrench,
} from "lucide-react";
import { lazy, Suspense, useMemo, useState } from "react";
import { toast } from "sonner";
import { Page, PageHeader } from "@/components/layout/page";
import {
  hostPageLabel,
  localizeScanFindingMessage,
  permissionMeta,
  PluginIconTile,
  riskHint,
  riskLabel,
  SegmentedControl,
  slotLabel,
} from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Checkbox } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import {
  buildSpecForTarget,
  effectiveRiskLevel,
  formatRevisionLabel,
  isArchiveSpec,
  isCommitSHA,
  isIncompatibleMorningVersion,
  isWarningScanFinding,
  parseGitHubSpec,
  parsePluginSourceInput,
  PERMISSION_ORDER,
  RELEASE_SEMVER_RE,
  classifyCatalogInstallMatch,
  specBaseOf,
  specRefOf,
} from "@/lib/plugin-helpers";
import { adminSettingsQuery } from "@/lib/admin-queries";
import {
  localizePluginText,
  localizePluginTitle,
  pluginCatalogQuery,
  pluginKeys,
  pluginListQuery,
  pluginSettingsQuery,
  selectLocalizedReadme,
} from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

const Markdown = lazy(() => import("@/components/markdown"));

export default function PluginReviewPage() {
  useLocale();
  const search = useSearch({ strict: false }) as { source?: string; name?: string };
  const initialSource = search.source?.trim() ?? "";
  return <PluginReviewContent key={initialSource} initialSource={initialSource} initialName={search.name} />;
}

function PluginReviewContent({ initialSource, initialName }: { initialSource: string; initialName?: string }) {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [activeSpec, setActiveSpec] = useState(initialSource);
  const [installMode, setInstallMode] = useState<"install" | "dev">("install");
  const [pinToMenu, setPinToMenu] = useState<boolean | null>(null);
  const [agreeExec, setAgreeExec] = useState(false);
  const [installing, setInstalling] = useState(false);
  const [installError, setInstallError] = useState("");
  const [docTab, setDocTab] = useState<"readme" | "changelog">("readme");
  const [versionPickerOpen, setVersionPickerOpen] = useState(false);
  const [rememberedSubdir, setRememberedSubdir] = useState("");
  const [selectedChoice, setSelectedChoice] = useState<{ kind: "channel" | "pinned"; value: string }>(() => {
    const gh = parseGitHubSpec(initialSource);
    if (gh) {
      if ((gh.isTreeUrl && !gh.isPinnedTreeRef) || !gh.ref) return { kind: "channel", value: "" };
      if (RELEASE_SEMVER_RE.test(gh.ref) || isCommitSHA(gh.ref)) return { kind: "pinned", value: gh.ref };
      return { kind: "channel", value: gh.ref };
    }
    const ref = specRefOf(initialSource);
    if (ref && RELEASE_SEMVER_RE.test(ref)) return { kind: "pinned", value: ref };
    if (ref) return { kind: "channel", value: ref };
    return { kind: "channel", value: "latest" };
  });

  const settingsQuery = useQuery(pluginSettingsQuery());
  const catalogQuery = useQuery(pluginCatalogQuery());
  const systemSettingsQuery = useQuery({ ...adminSettingsQuery(), retry: false });

  const effectivePin = pinToMenu ?? settingsQuery.data?.pinNewPagesDefault ?? true;
  const parsed = useMemo(() => parsePluginSourceInput(activeSpec), [activeSpec]);
  const isLocal = parsed.state === "source" && parsed.kind === "local";
  const isGitHub = parsed.state === "source" && parsed.kind === "github";
  const isArchive = parsed.state === "source" && (parsed.archive || isArchiveSpec(activeSpec));
  const isInsecure = parsed.state === "source" && parsed.insecure;

  const previewQuery = useQuery({
    queryKey: ["plugin-resolve-source-preview", activeSpec],
    enabled: Boolean(activeSpec),
    retry: false,
    staleTime: 0,
    queryFn: async () =>
      unwrap<Schemas["http.PluginResolveSourceResp"]>(
        client.POST("/api/v1/plugins/resolve-source", { body: { source: activeSpec } }),
      ),
  });

  const resolved = previewQuery.data;
  const preview = resolved?.kind === "plugin" ? resolved.plugin : undefined;
  const collection = resolved?.kind === "collection" ? resolved.collection : undefined;

  const installedQuery = useQuery({
    ...pluginListQuery(true),
    enabled: Boolean(collection),
  });

  const installedByName = useMemo(() => {
    const map = new Map<string, Schemas["http.PluginResp"]>();
    for (const pkg of installedQuery.data ?? []) {
      map.set(pkg.name, pkg);
    }
    return map;
  }, [installedQuery.data]);

  const effectiveSubdir = preview?.source?.subdir || rememberedSubdir;

  const resolvedTreeBranch = useMemo(() => {
    const gh = parseGitHubSpec(activeSpec);
    if (!gh?.isTreeUrl || gh.isPinnedTreeRef || !gh.ref) return "";
    const sub = preview?.source?.subdir?.replace(/^\/+|\/+$/g, "") ?? "";
    if (sub && gh.ref.endsWith(`/${sub}`)) {
      return gh.ref.slice(0, -(sub.length + 1));
    }
    return gh.ref;
  }, [activeSpec, preview?.source?.subdir]);

  const effectiveSelectedChoice = useMemo(() => {
    const gh = parseGitHubSpec(activeSpec);
    if (selectedChoice.kind === "channel" && selectedChoice.value === "" && isGitHub) {
      if (resolvedTreeBranch) {
        return { kind: "channel" as const, value: resolvedTreeBranch };
      }
      if (
        !gh?.isTreeUrl &&
        preview?.channels &&
        Object.prototype.hasOwnProperty.call(preview.channels, "latest")
      ) {
        return { kind: "channel" as const, value: "latest" };
      }
    }
    return selectedChoice;
  }, [selectedChoice, activeSpec, isGitHub, resolvedTreeBranch, preview?.channels]);

  const catalogEntry = useMemo(
    () =>
      catalogQuery.data?.plugins?.find(
        (c) => c.name === (preview?.name || initialName) || c.spec === initialSource,
      ),
    [catalogQuery.data?.plugins, preview?.name, initialName, initialSource],
  );

  const channelEntries = useMemo(() => {
    const entries = Object.entries(preview?.channels ?? {});
    if (entries.length > 0) {
      const hasResolvedBranch = resolvedTreeBranch && entries.some(([ch]) => ch === resolvedTreeBranch);
      const merged: [string, string][] =
        resolvedTreeBranch && !hasResolvedBranch && preview?.version
          ? [[resolvedTreeBranch, preview.version], ...entries]
          : entries;
      return merged.sort(([a], [b]) => (a === "latest" ? -1 : b === "latest" ? 1 : a.localeCompare(b)));
    }
    if (isGitHub && preview?.version) {
      const gh = parseGitHubSpec(initialSource);
      const trackVal = resolvedTreeBranch || (gh && !gh.isTreeUrl ? gh.ref : "");
      return [[trackVal, preview.version]] as [string, string][];
    }
    if (!isLocal && !isArchive && preview?.version) {
      return [[effectiveSelectedChoice.kind === "channel" ? effectiveSelectedChoice.value : "latest", preview.version]] as [string, string][];
    }
    return [] as [string, string][];
  }, [preview?.channels, preview?.version, isGitHub, initialSource, isLocal, isArchive, effectiveSelectedChoice.kind, effectiveSelectedChoice.value]);

  const versionEntries = useMemo(() => {
    if (preview?.availableVersions && preview.availableVersions.length > 0) {
      return preview.availableVersions;
    }
    if (!isLocal && !isArchive && preview?.version) {
      return [{ version: preview.version, current: true }];
    }
    return [];
  }, [preview?.availableVersions, preview?.version, isLocal, isArchive]);

  const displayTitle = preview
    ? localizePluginTitle(preview.title || preview.name, preview.titles, locale)
    : initialName || pt("NavDiscover");
  const displayDescription = preview
    ? localizePluginText(preview.description, preview.descriptions, locale)
    : "";
  const headingName = preview?.name || initialName || pt("NavDiscover");
  const breadcrumbs = [
    { label: pt("NavDiscover"), link: { to: "/settings/plugins/discover" as const } },
  ];

  const handleInstall = async () => {
    if (!preview || installing) return;
    setInstalling(true);
    setInstallError("");
    try {
      const body: Schemas["http.PluginInstallSourceReq"] = {
        source: activeSpec,
        ...(isLocal && installMode === "dev" ? { mode: "dev" as const } : {}),
        ...(preview.digest ? { approvedDigest: preview.digest } : {}),
      };
      const installed = await unwrap<Schemas["http.PluginInstalledResp"]>(
        client.POST("/api/v1/plugins/install", { body }),
      );
      const standalonePageIDs = (preview.pages ?? []).filter((p) => !p.replaces).map((p) => p.id);
      if (effectivePin && standalonePageIDs.length > 0) {
        try {
          await unwrap(
            client.PUT("/api/v1/plugins/{name}/pin", {
              params: { path: { name: installed.name } },
              body: { pinnedPages: standalonePageIDs },
            }),
          );
        } catch (pinErr) {
          toast.warning(errorMessage(pinErr));
        }
      }
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: pluginKeys.all() }),
        queryClient.invalidateQueries({ queryKey: pluginKeys.settings() }),
        queryClient.invalidateQueries({ queryKey: pluginKeys.filesAll() }),
      ]);
      toast.success(formatMessage(pt("ReviewInstallSucceeded"), { name: installed.name }));
      void navigate({
        to: "/settings/plugins/installed/$name",
        params: { name: installed.name },
        search: {},
        replace: true,
      });
    } catch (err) {
      setInstallError(errorMessage(err));
    } finally {
      setInstalling(false);
    }
  };

  if (!initialSource) {
    return (
      <Page width="settings">
        <PageHeader title={pt("NavDiscover")} crumbs={breadcrumbs} />
        <div className="grid justify-items-center gap-3 py-12 text-center">
          <p className="text-sm text-muted-foreground">{pt("ReviewFailedTitle")}</p>
          <Button variant="outline" onClick={() => void navigate({ to: "/settings/plugins/discover" })}>
            {pt("ReviewBackToDiscover")}
          </Button>
        </div>
      </Page>
    );
  }

  const perms = preview
    ? [
        ...PERMISSION_ORDER.filter((k) => preview.permissions?.includes(k)),
        ...(preview.permissions ?? []).filter((k) => !(PERMISSION_ORDER as readonly string[]).includes(k)),
      ]
    : [];
  const hasExec = Boolean(perms.includes("exec") || preview?.execWarning);
  const risk = preview
    ? effectiveRiskLevel({
        riskLevel: preview.riskLevel,
        permissions: preview.permissions,
        ui: {
          pages: preview.pages?.map((p) => ({ id: p.id, title: p.title, replaces: p.replaces })),
          panels: preview.panels?.map((p) => ({ id: p.id, title: p.title, slot: p.slot, channelTypes: p.channelTypes })),
          actions: preview.actions?.map((a) => ({ id: a.id, title: a.title, placement: a.placement, channelTypes: a.channelTypes })),
        },
        tools: (preview.tools ?? []).map((t) => ({ name: t.name, description: "", inputSchema: {} })),
        hooks: preview.hooks?.map((h) => ({ point: h.point, script: "", calls: 0, failures: 0, avgMs: 0, maxMs: 0, timeoutMs: 0 })),
      })
    : "declarative";

  const conflict = preview?.conflict;
  const localConflict = Boolean(conflict && conflict.existingOrigin === "local" && !conflict.sameSource);
  const crossSourceConflict = Boolean(conflict && !localConflict && !conflict.sameSource && conflict.overwriteBlocked);
  const alreadyInstalled = Boolean(conflict && !localConflict && !crossSourceConflict);
  const hasStandalonePages = Boolean(preview?.pages?.some((p) => !p.replaces));

  const includesRows: { key: string; Icon: typeof LayoutDashboard; text: string; sub?: string }[] = [];
  if (preview) {
    if (preview.pages?.length) {
      includesRows.push({
        key: "pages",
        Icon: LayoutDashboard,
        text: formatMessage(pt("ContentsPages"), { count: preview.pages.length }),
        sub: preview.pages
          .map((g) => (g.replaces ? `${g.title} (${hostPageLabel(g.replaces)})` : g.title))
          .join("、"),
      });
    }
    if (preview.panels?.length) {
      includesRows.push({
        key: "panels",
        Icon: PanelRight,
        text: formatMessage(pt("ContentsPanels"), { count: preview.panels.length }),
        sub: preview.panels.map((p) => `${p.title} (${slotLabel(p.slot)})`).join("、"),
      });
    }
    if (preview.actions?.length) {
      includesRows.push({
        key: "actions",
        Icon: MoreHorizontal,
        text: formatMessage(pt("ContentsActions"), { count: preview.actions.length }),
        sub: preview.actions.map((a) => `${a.title} (${slotLabel(a.placement)})`).join("、"),
      });
    }
    if (preview.skills?.length) {
      includesRows.push({
        key: "skills",
        Icon: BookOpen,
        text: formatMessage(pt("ContentsSkills"), { count: preview.skills.length }),
        sub: preview.skills.join("、"),
      });
    }
    if (preview.bots?.length) {
      includesRows.push({
        key: "bots",
        Icon: Bot,
        text: formatMessage(pt("ContentsBots"), { count: preview.bots.length }),
        sub: preview.bots.join("、"),
      });
    }
    if (preview.rules?.length) {
      includesRows.push({
        key: "rules",
        Icon: ListChecks,
        text: formatMessage(pt("ContentsRules"), { count: preview.rules.length }),
        sub: preview.rules.join("、"),
      });
    }
    if (preview.tools?.length) {
      includesRows.push({
        key: "tools",
        Icon: Wrench,
        text: formatMessage(pt("ContentsTools"), { count: preview.tools.length }),
        sub: preview.tools.map((t) => t.name).join("、"),
      });
    }
    if (preview.hooks?.length) {
      includesRows.push({
        key: "hooks",
        Icon: Route,
        text: formatMessage(pt("ContentsHooks"), { moments: preview.hooks.map((h) => h.point).join("、") }),
      });
    }
    if (preview.templates?.length) {
      includesRows.push({
        key: "templates",
        Icon: Table2,
        text: formatMessage(pt("ContentsTables"), { names: preview.templates.join("、") }),
      });
    }
  }

  const checkLines: string[] = [];
  if (preview) {
    if (isLocal) {
      checkLines.push(pt("ReviewCheckManifest"));
    } else {
      if (preview.source?.revision) {
        checkLines.push(formatMessage(pt("ReviewCheckRevision"), { revision: preview.source.revision }));
      }
      if (preview.source?.discoveredSubdir) {
        checkLines.push(formatMessage(pt("ReviewCheckDiscoveredSubdir"), { subdir: preview.source.discoveredSubdir }));
      }
      if (preview.digest) {
        checkLines.push(formatMessage(pt("ReviewCheckDigest"), { digest: preview.digest.slice(0, 16) }));
      }
      if (preview.ignoredFileCount) {
        checkLines.push(formatMessage(pt("ReviewCheckIgnored"), { count: preview.ignoredFileCount }));
      }
    }
  }

  const localizedReadme = selectLocalizedReadme(preview?.readme, preview?.readmes, locale);
  const readmeText = localizedReadme.trim() || displayDescription || "";
  const changelogText = preview?.changelog?.trim() || catalogEntry?.changelog?.trim() || "";
  const hasChangelog = Boolean(changelogText);
  const isSourceArchiveFallback = preview?.source?.resolvedFrom === "source_archive_fallback";

  const canPickVersion = !isLocal && !isArchive && (channelEntries.length > 0 || versionEntries.length > 0);
  const incompatibleMorning = isIncompatibleMorningVersion(
    preview?.engines?.morning,
    systemSettingsQuery.data?.version,
  );

  const selectVersionOrChannel = (next: { kind: "channel" | "pinned"; value: string }) => {
    if (effectiveSubdir && !rememberedSubdir) {
      setRememberedSubdir(effectiveSubdir);
    }
    setSelectedChoice(next);
    setActiveSpec(
      next.kind === "channel" && next.value === ""
        ? initialSource
        : buildSpecForTarget(initialSource, next.value, effectiveSubdir),
    );
    setAgreeExec(false);
    setInstallError("");
    setVersionPickerOpen(false);
  };

  return (
    <Page width="settings">
      <PageHeader
        title={
          collection
            ? pt("ReviewCollectionTitle")
            : formatMessage(pt("ReviewInstallHeading"), { name: headingName })
        }
        crumbs={breadcrumbs}
      />

      {previewQuery.isPending ? (
        <div className="grid max-w-[1120px] gap-6 md:grid-cols-[minmax(0,1fr)_344px]">
          <div className="grid gap-3">
            <Skeleton className="h-14 w-2/3" />
            <Skeleton className="h-64" />
          </div>
          <Skeleton className="h-96" />
        </div>
      ) : previewQuery.isError ? (
        <div className="grid max-w-xl gap-4">
          <LoadError
            resource="plugins"
            error={previewQuery.error}
            onRetry={() => void previewQuery.refetch()}
          />
          <div>
            <Button variant="outline" onClick={() => void navigate({ to: "/settings/plugins/discover" })}>
              {pt("ReviewBackToDiscover")}
            </Button>
          </div>
        </div>
      ) : collection ? (
        <div className="grid max-w-[1080px] gap-5">
          <header className="grid gap-2">
            <div className="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
              <span className="font-mono text-foreground wrap-anywhere">
                {specBaseOf(collection.source?.spec || activeSpec)}
              </span>
              {collection.source?.revision && (
                <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 font-mono text-xs font-normal">
                  {collection.source.revision}
                </Badge>
              )}
              {collection.truncated && (
                <Badge tone="warning" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                  {formatMessage(pt("ReviewCollectionTruncated"), { count: collection.items.length })}
                </Badge>
              )}
            </div>
            <p className="text-sm text-muted-foreground">
              {formatMessage(pt("ReviewCollectionLead"), { count: collection.items.length })}
            </p>
            {collection.source?.resolvedFrom === "source_archive_fallback" && (
              <div
                role="status"
                className="flex items-start gap-2 rounded-card bg-warning-soft px-3.5 py-2.5 text-sm text-warning"
              >
                <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
                <span className="wrap-anywhere">{pt("ReviewSourceArchiveFallbackWarning")}</span>
              </div>
            )}
          </header>

          <div className="grid gap-3 [grid-template-columns:repeat(auto-fill,minmax(min(360px,100%),1fr))]">
            {collection.items.map((item) => {
              const itemTitle = localizePluginTitle(
                item.title || item.name || item.subdir,
                item.titles,
                locale,
              );
              const itemDescription = localizePluginText(
                item.description || "",
                item.descriptions,
                locale,
              );
              const installed = !item.invalidError && !item.duplicateName && item.name
                ? installedByName.get(item.name)
                : undefined;
              const match = classifyCatalogInstallMatch(installed, item.spec);
              const isSameSourceInstalled = match === "installed";
              const isLocalOrDevInstalled = match === "local_or_dev";
              const isCrossSourceConflict = match === "source_conflict";
              const localOrDevBadgeLabel =
                installed?.builtin || installed?.origin === "builtin"
                  ? pt("OriginBuiltin")
                  : installed?.origin === "dev"
                    ? pt("OriginDev")
                    : pt("DiscoverInstalledLocalBadge");
              const isDisabledItem = Boolean(item.invalidError || item.duplicateName);

              return (
                <article
                  key={item.subdir}
                  className="flex flex-col gap-3 rounded-card border border-border bg-card p-4"
                >
                  <div className="flex items-start gap-3">
                    <PluginIconTile name={item.name || item.subdir} icon={item.icon} size="md" />
                    <div className="grid min-w-0 flex-1 gap-0.5">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <h2 className="truncate text-sm font-semibold text-foreground">{itemTitle}</h2>
                        {item.version && (
                          <span className="font-mono text-xs text-muted-foreground">{item.version}</span>
                        )}
                      </div>
                      <span className="font-mono text-xs text-muted-foreground wrap-anywhere">{item.subdir}</span>
                    </div>
                    <div className="flex shrink-0 items-center gap-1.5">
                      {!item.invalidError && item.riskLevel && (
                        <Badge
                          tone={item.riskLevel === "elevated" ? "warning" : "neutral"}
                          title={riskHint(item.riskLevel)}
                          className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal"
                        >
                          {riskLabel(item.riskLevel)}
                        </Badge>
                      )}
                      {isSameSourceInstalled && (
                        <Badge tone="success" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          {pt("DiscoverInstalledBadge")}
                        </Badge>
                      )}
                      {isLocalOrDevInstalled && (
                        <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          {localOrDevBadgeLabel}
                        </Badge>
                      )}
                      {isCrossSourceConflict && (
                        <Badge tone="warning" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          {pt("ReviewCollectionConflictBadge")}
                        </Badge>
                      )}
                    </div>
                  </div>

                  {itemDescription && (
                    <p className="text-xs leading-relaxed text-muted-foreground wrap-anywhere">
                      {itemDescription}
                    </p>
                  )}

                  {item.invalidError && (
                    <div role="alert" className="flex items-start gap-2 rounded-control bg-destructive-soft px-2.5 py-2 text-xs text-destructive">
                      <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                      <span className="wrap-anywhere">{item.invalidError}</span>
                    </div>
                  )}

                  {!item.invalidError && item.duplicateName && (
                    <div role="alert" className="flex items-start gap-2 rounded-control bg-warning-soft px-2.5 py-2 text-xs text-warning">
                      <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                      <span className="wrap-anywhere">{pt("ReviewCollectionDuplicateName")}</span>
                    </div>
                  )}

                  <div className="mt-auto flex items-center justify-end gap-2 pt-1">
                    {isDisabledItem ? (
                      <Button size="sm" variant="outline" disabled>
                        {pt("ReviewCollectionUnavailable")}
                      </Button>
                    ) : (isSameSourceInstalled || isLocalOrDevInstalled) && installed ? (
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={() =>
                          void navigate({
                            to: "/settings/plugins/installed/$name",
                            params: { name: installed.name },
                            search: {},
                          })
                        }
                      >
                        {pt("ReviewCollectionViewInstalled")}
                      </Button>
                    ) : isCrossSourceConflict && installed ? (
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={() =>
                          void navigate({
                            to: "/settings/plugins/installed/$name",
                            params: { name: installed.name },
                            search: {},
                          })
                        }
                      >
                        {pt("ReviewCollectionViewConflict")}
                      </Button>
                    ) : (
                      <Button
                        size="sm"
                        onClick={() =>
                          void navigate({
                            to: "/settings/plugins/review",
                            search: {
                              source: item.spec,
                              ...(item.name ? { name: item.name } : {}),
                            },
                          })
                        }
                      >
                        {pt("ReviewCollectionReviewAndInstall")}
                      </Button>
                    )}
                  </div>
                </article>
              );
            })}
          </div>
        </div>
      ) : preview ? (
        <div className="grid max-w-[1120px] gap-6">
          <header className="flex flex-wrap items-center gap-4">
            <PluginIconTile name={preview.name} icon={preview.icon} size="xl" />
            <div className="min-w-[240px] flex-1">
              <h2 className="text-xl font-semibold text-foreground wrap-anywhere">
                {displayTitle}
              </h2>
              <p className="text-sm text-muted-foreground">{displayDescription}</p>
            </div>
          </header>

          <div className="flex flex-wrap items-start gap-8 lg:gap-12">
            <section className="grid min-w-0 flex-[999_1_460px] gap-4">
              {hasChangelog && (
                <SegmentedControl<"readme" | "changelog">
                  ariaLabel="README"
                  value={docTab}
                  onChange={setDocTab}
                  className="justify-self-start"
                  options={[
                    { value: "readme", label: "README" },
                    { value: "changelog", label: "CHANGELOG" },
                  ]}
                />
              )}
              <div className="max-w-[720px] rounded-card border border-border-subtle bg-card p-5 text-sm leading-relaxed text-foreground">
                <Suspense fallback={<Skeleton className="h-32" />}>
                  <Markdown
                    text={
                      docTab === "changelog" && changelogText
                        ? changelogText
                        : readmeText
                    }
                  />
                </Suspense>
              </div>
            </section>

            <aside
              aria-label={pt("Install")}
              className="w-full min-w-0 flex-[1_1_344px] rounded-card border border-border bg-card"
            >
              <div className="grid gap-3 p-4">
                {canPickVersion && (
                  <div className="grid gap-1.5">
                    <span className="text-xs text-muted-foreground">{pt("ReviewVersionLabel")}</span>
                    <div className="relative">
                      <button
                        type="button"
                        aria-haspopup="listbox"
                        aria-expanded={versionPickerOpen}
                        onClick={() => setVersionPickerOpen((v) => !v)}
                        className="flex h-8 w-full items-center gap-2 rounded-control border border-input bg-background px-2.5 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
                      >
                        <span className="font-medium text-foreground">
                          {effectiveSelectedChoice.kind === "pinned"
                            ? (isCommitSHA(effectiveSelectedChoice.value)
                                ? formatRevisionLabel(effectiveSelectedChoice.value)
                                : (effectiveSelectedChoice.value || preview.version))
                            : (effectiveSelectedChoice.value || pt("TrackDefaultBranch"))}
                        </span>
                        <span className="flex-1 text-left font-mono text-xs text-muted-foreground">
                          {effectiveSelectedChoice.kind === "pinned" ? pt("TrackPinned") : preview.version}
                        </span>
                        <ChevronsUpDown className="size-3.5 text-muted-foreground" aria-hidden />
                      </button>
                      {versionPickerOpen && (
                        <div
                          role="listbox"
                          aria-label={pt("ReviewVersionLabel")}
                          className="absolute top-[calc(100%+4px)] right-0 left-0 z-20 max-h-72 overflow-y-auto rounded-card border bg-popover p-1.5 shadow-popover"
                        >
                          {channelEntries.length > 0 && (
                            <>
                              <div className="px-2 py-1 text-[11px] font-medium text-faint">
                                {pt("ReviewVersionGroupTrack")}
                              </div>
                              {channelEntries.map(([ch, ver]) => {
                                const selected = effectiveSelectedChoice.kind === "channel" && effectiveSelectedChoice.value === ch;
                                return (
                                  <button
                                    key={`ch:${ch}`}
                                    type="button"
                                    role="option"
                                    aria-selected={selected}
                                    onClick={() => selectVersionOrChannel({ kind: "channel", value: ch })}
                                    className="flex min-h-[30px] w-full items-center gap-2 rounded-control px-2 text-sm hover:bg-hover"
                                  >
                                    <span>{ch || pt("TrackDefaultBranch")}</span>
                                    <span className="flex-1 text-left font-mono text-xs text-muted-foreground">
                                      {ver}
                                    </span>
                                    {selected && <Check className="size-3.5" />}
                                  </button>
                                );
                              })}
                            </>
                          )}

                          {versionEntries.length > 0 && (
                            <>
                              <div className="mt-1 px-2 py-1 text-[11px] font-medium text-faint">
                                {pt("ReviewVersionGroupPin")}
                              </div>
                              {versionEntries.map((entry) => {
                                const selected = effectiveSelectedChoice.kind === "pinned" && effectiveSelectedChoice.value === entry.version;
                                return (
                                  <button
                                    key={`ver:${entry.version}`}
                                    type="button"
                                    role="option"
                                    aria-selected={selected}
                                    onClick={() => selectVersionOrChannel({ kind: "pinned", value: entry.version })}
                                    className="flex min-h-[30px] w-full items-center gap-2 rounded-control px-2 text-sm hover:bg-hover"
                                  >
                                    <span className="font-mono">{entry.version}</span>
                                    <span className="flex-1 text-left text-xs text-muted-foreground">
                                      {entry.publishedAt ? entry.publishedAt.slice(0, 10) : pt("TrackPinned")}
                                    </span>
                                    {selected && <Check className="size-3.5" />}
                                  </button>
                                );
                              })}
                            </>
                          )}
                        </div>
                      )}
                    </div>
                  </div>
                )}
                {incompatibleMorning && preview.engines?.morning && (
                  <Badge tone="warning" className="w-fit rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                    {formatMessage(pt("DiscoverRequiresMorning"), {
                      version: preview.engines.morning.replace(/^>=\s*/, ""),
                    })}
                  </Badge>
                )}

                {isLocal && (
                  <div className="grid gap-1.5">
                    <span className="text-xs text-muted-foreground">{pt("ReviewInstallMode")}</span>
                    <SegmentedControl<"install" | "dev">
                      ariaLabel={pt("ReviewInstallMode")}
                      value={installMode}
                      onChange={setInstallMode}
                      className="justify-self-start"
                      options={[
                        { value: "install", label: pt("ReviewModeCopy") },
                        { value: "dev", label: pt("ReviewModeDev") },
                      ]}
                    />
                  </div>
                )}

                <div className="grid gap-1">
                  <span className="text-xs text-muted-foreground">{pt("ReviewSourceLabel")}</span>
                  <span className="font-mono text-xs text-foreground wrap-anywhere">
                    {specBaseOf(activeSpec)}
                  </span>
                  {isInsecure && (
                    <Badge tone="warning" className="w-fit rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                      {pt("ReviewInsecureHttp")}
                    </Badge>
                  )}
                </div>

                {isSourceArchiveFallback && (
                  <div
                    role="status"
                    className="flex items-start gap-2 rounded-card bg-warning-soft px-3 py-2 text-xs text-warning"
                  >
                    <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                    <span className="wrap-anywhere">{pt("ReviewSourceArchiveFallbackWarning")}</span>
                  </div>
                )}

                {checkLines.length > 0 && (
                  <details className="text-xs">
                    <summary className="flex cursor-pointer list-none items-center gap-1.5 font-medium text-foreground select-none [&::-webkit-details-marker]:hidden">
                      <Check className="size-3.5 text-success" aria-hidden />
                      {pt("ReviewVerifiedSummary")}
                    </summary>
                    <ul className="mt-1.5 grid gap-1 pl-5 text-muted-foreground">
                      {checkLines.map((line, i) => (
                        <li key={i} className="wrap-anywhere">{line}</li>
                      ))}
                    </ul>
                  </details>
                )}
              </div>

              <div className="grid gap-2 border-t border-border-subtle p-4">
                <div className="flex items-center gap-2">
                  <h2 className="flex-1 text-sm font-semibold text-foreground">{pt("ReviewPermissionsTitle")}</h2>
                  <Badge
                    tone={risk === "elevated" ? "warning" : "neutral"}
                    title={riskHint(risk)}
                    className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal"
                  >
                    {riskLabel(risk)}
                  </Badge>
                </div>

                <ul className="grid gap-2">
                  {perms.length === 0 ? (
                    <li className="flex items-start gap-2.5 text-sm">
                      <Check className="mt-0.5 size-4 shrink-0 text-success" aria-hidden />
                      <span className="font-medium text-foreground">{pt("PermNone")}</span>
                    </li>
                  ) : (
                    perms.map((key) => {
                      const meta = permissionMeta(key);
                      const sub =
                        key === "net" && preview.domains?.length
                          ? preview.domains.join("、")
                          : meta.desc;
                      return (
                        <li key={key} className="flex items-start gap-2.5 text-sm">
                          <meta.Icon
                            className={cn(
                              "mt-0.5 size-4 shrink-0",
                              meta.elevated ? "text-warning" : "text-muted-foreground",
                            )}
                            aria-hidden
                          />
                          <div className="min-w-0 flex-1">
                            <div className="font-medium text-foreground">{meta.label}</div>
                            {sub && <div className="text-xs text-muted-foreground wrap-anywhere">{sub}</div>}
                          </div>
                        </li>
                      );
                    })
                  )}
                  {(preview.findings ?? []).map((f, idx) => {
                    const isWarning = isWarningScanFinding(f);
                    return (
                      <li key={idx} className="flex items-start gap-2.5 text-sm">
                        {isWarning ? (
                          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                        ) : (
                          <Info className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                        )}
                        <div className="min-w-0 flex-1">
                          <div className={cn(isWarning ? "font-medium text-foreground" : "text-muted-foreground")}>
                            {localizeScanFindingMessage(f.message)}
                          </div>
                          <div className="font-mono text-xs text-muted-foreground wrap-anywhere">
                            {f.file}{f.line ? `:${f.line}` : ""}
                          </div>
                        </div>
                      </li>
                    );
                  })}
                  {!perms.includes("net") &&
                    ((preview.domains?.length ?? 0) > 0 || (preview.approvedCapabilities?.domains?.length ?? 0) > 0) && (
                      <li className="flex items-start gap-2.5 text-sm">
                        <AlertTriangle className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                        <div className="min-w-0 flex-1">
                          <div className="font-medium text-foreground">{pt("IntroTechDomains")}</div>
                          <div className="font-mono text-xs text-muted-foreground wrap-anywhere">
                            {(preview.domains?.length ? preview.domains : (preview.approvedCapabilities?.domains ?? [])).join("、")}
                          </div>
                        </div>
                      </li>
                    )}
                </ul>
              </div>

              {includesRows.length > 0 && (
                <div className="grid gap-2 border-t border-border-subtle p-4">
                  <h2 className="text-sm font-semibold text-foreground">{pt("ReviewContentsTitle")}</h2>
                  <ul className="grid gap-1.5">
                    {includesRows.map((row) => (
                      <li key={row.key} title={row.sub} className="flex items-start gap-2.5 text-sm text-foreground">
                        <row.Icon className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                        <span className="wrap-anywhere">{row.text}</span>
                      </li>
                    ))}
                  </ul>
                </div>
              )}

              <div className="sticky bottom-0 grid gap-3 rounded-b-card border-t border-border-subtle bg-card p-4">
                {localConflict ? (
                  <>
                    <div role="alert" className="grid gap-1 rounded-card bg-warning-soft px-3.5 py-2.5 text-sm text-warning">
                      <span className="font-semibold">{pt("ReviewConflictLocalTitle")}</span>
                      <span className="wrap-anywhere">{pt("ReviewConflictLocalBody")}</span>
                      {conflict?.existingPath && (
                        <span className="font-mono text-xs wrap-anywhere">{conflict.existingPath}</span>
                      )}
                    </div>
                    <Button
                      variant="outline"
                      onClick={() =>
                        void navigate({
                          to: "/settings/plugins/installed/$name",
                          params: { name: preview.name },
                          search: {},
                        })
                      }
                    >
                      {pt("ReviewConflictLocalView")}
                    </Button>
                  </>
                ) : crossSourceConflict ? (
                  <>
                    <div role="alert" className="grid gap-1.5 rounded-card bg-warning-soft px-3.5 py-2.5 text-sm text-warning">
                      <span className="font-semibold">{pt("ReviewConflictCrossSourceTitle")}</span>
                      {(conflict?.existingSourceSpec || conflict?.existingPath || conflict?.existingOrigin) && (
                        <div className="grid gap-0.5 text-xs">
                          <span className="opacity-80">{pt("ReviewConflictCrossSourceExisting")}</span>
                          <span className="font-mono wrap-anywhere">
                            {conflict.existingSourceSpec || conflict.existingPath || conflict.existingOrigin}
                          </span>
                        </div>
                      )}
                      <div className="grid gap-0.5 text-xs">
                        <span className="opacity-80">{pt("ReviewConflictCrossSourceCandidate")}</span>
                        <span className="font-mono wrap-anywhere">{specBaseOf(activeSpec)}</span>
                      </div>
                      <span className="text-xs leading-relaxed wrap-anywhere">
                        {formatMessage(pt("ReviewConflictCrossSourceBody"), { name: preview.name })}
                      </span>
                    </div>
                    <Button disabled>{pt("Install")}</Button>
                    <Button
                      variant="outline"
                      onClick={() =>
                        void navigate({
                          to: "/settings/plugins/installed/$name",
                          params: { name: preview.name },
                          search: {},
                        })
                      }
                    >
                      {pt("ReviewConflictCrossSourceView")}
                    </Button>
                  </>
                ) : alreadyInstalled ? (
                  <Button
                    variant="outline"
                    onClick={() =>
                      void navigate({
                        to: "/settings/plugins/installed/$name",
                        params: { name: preview.name },
                        search: {},
                      })
                    }
                  >
                    {pt("ReviewAlreadyInstalled")}
                  </Button>
                ) : (
                  <>
                    {hasStandalonePages && (
                      <label className="flex cursor-pointer items-center gap-2.5 text-sm">
                        <Checkbox
                          checked={effectivePin}
                          onCheckedChange={(checked) => setPinToMenu(checked === true)}
                        />
                        <span>{pt("ReviewPinToMenu")}</span>
                      </label>
                    )}
                    {hasExec && (
                      <label className="flex cursor-pointer items-start gap-2.5 text-sm font-medium">
                        <Checkbox
                          checked={agreeExec}
                          onCheckedChange={(checked) => setAgreeExec(checked === true)}
                          className="mt-0.5"
                        />
                        <span>{pt("ReviewAgreeExec")}</span>
                      </label>
                    )}
                    {installError && (
                      <p role="alert" className="text-xs text-destructive wrap-anywhere">{installError}</p>
                    )}
                    <Button
                      loading={installing}
                      disabled={hasExec && !agreeExec}
                      onClick={() => void handleInstall()}
                    >
                      {installing ? pt("ReviewInstalling") : pt("Install")}
                    </Button>
                  </>
                )}
              </div>
            </aside>
          </div>
        </div>
      ) : null}
    </Page>
  );
}
