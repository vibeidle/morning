import { useQuery } from "@tanstack/react-query";
import {
  BookOpen,
  Bot,
  Check,
  ChevronRight,
  LayoutDashboard,
  ListChecks,
  MoreHorizontal,
  PanelRight,
  Route,
  Table2,
  Wrench,
} from "lucide-react";
import { lazy, Suspense, useEffect, useMemo, useState } from "react";
import {
  hookPointLabel,
  hostPageLabel,
  localizeScanFindingMessage,
  permissionMeta,
  riskHint,
  riskLabel,
  SegmentedControl,
  slotLabel,
} from "@/components/plugins/plugin-ui-meta";
import { Badge, Skeleton } from "@/components/ui/display";
import {
  effectiveRiskLevel,
  isWarningScanFinding,
  PERMISSION_ORDER,
  type PluginDetail,
} from "@/lib/plugin-helpers";
import {
  isDeprecatedActionPlacement,
  isRootLocalizedReadmePath,
  isRootReadmePath,
  localizePluginText,
  localizePluginTitle,
  pluginConfigQuery,
  pluginDocsQuery,
  pluginFilesQuery,
  selectLocalizedDoc,
} from "@/lib/plugins";
import { cn, formatDateTime } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

const Markdown = lazy(() => import("@/components/markdown"));

const LOGICAL_README_TAB = "__readme__";

export function DetailIntroTab({
  detail,
  initialDoc,
  onNavigateTab,
  onOpenTable,
}: {
  detail: PluginDetail;
  initialDoc?: string;
  onNavigateTab: (tab: string, opts?: { view?: string; at?: string }) => void;
  onOpenTable: (nodeID: string) => void;
}) {
  const locale = useLocale();
  const docsQuery = useQuery(pluginDocsQuery(detail.name));
  const configQuery = useQuery({
    ...pluginConfigQuery(detail.name),
    enabled: Boolean(detail.configurable),
  });

  const docs = useMemo(
    () => (docsQuery.data ?? []).filter((d) => (d.path || d.name) !== "plugin.json"),
    [docsQuery.data],
  );
  const firstSkillFile = detail.skills[0]?.file;
  const versionKey = `${detail.digest ?? ""}:${detail.epoch ?? ""}`;
  const fallbackSkillQuery = useQuery({
    ...pluginFilesQuery(detail.name, firstSkillFile, versionKey),
    enabled: Boolean(docs.length === 0 && !docsQuery.isPending && firstSkillFile),
  });

  const { readmeDocs, otherDocs, tabOptions } = useMemo(() => {
    const readmes: typeof docs = [];
    const others: typeof docs = [];
    const options: { value: string; label: string }[] = [];
    let addedReadmeTab = false;
    for (const d of docs) {
      const path = d.path || d.name;
      if (isRootLocalizedReadmePath(path)) {
        readmes.push(d);
        if (!addedReadmeTab) {
          addedReadmeTab = true;
          options.push({ value: LOGICAL_README_TAB, label: "README" });
        }
      } else {
        others.push(d);
        options.push({
          value: path,
          label: path.replace(/^docs\//i, "").replace(/\.md$/i, ""),
        });
      }
    }
    return { readmeDocs: readmes, otherDocs: others, tabOptions: options };
  }, [docs]);

  const [selectedDoc, setSelectedDoc] = useState<string>(() => {
    if (!initialDoc || isRootReadmePath(initialDoc)) return LOGICAL_README_TAB;
    return initialDoc;
  });

  useEffect(() => {
    if (!initialDoc) return;
    setSelectedDoc(isRootReadmePath(initialDoc) ? LOGICAL_README_TAB : initialDoc);
  }, [initialDoc]);

  const { activeDoc, activeTabValue } = useMemo(() => {
    if (selectedDoc && selectedDoc !== LOGICAL_README_TAB) {
      const explicitReadme = readmeDocs.find((d) => (d.path || d.name) === selectedDoc);
      if (explicitReadme) {
        return { activeDoc: explicitReadme, activeTabValue: LOGICAL_README_TAB };
      }
      const matchedOther = otherDocs.find((d) => (d.path || d.name) === selectedDoc);
      if (matchedOther) {
        return { activeDoc: matchedOther, activeTabValue: matchedOther.path || matchedOther.name };
      }
    }
    if (readmeDocs.length > 0) {
      return {
        activeDoc: selectLocalizedDoc(readmeDocs, locale),
        activeTabValue: LOGICAL_README_TAB,
      };
    }
    const first = otherDocs[0];
    return {
      activeDoc: first,
      activeTabValue: first ? first.path || first.name : "",
    };
  }, [selectedDoc, readmeDocs, otherDocs, locale]);

  const localizedDescription = localizePluginText(detail.description, detail.descriptions, locale);
  const markdownContent = useMemo(() => {
    if (activeDoc?.content?.trim()) return activeDoc.content;
    if (fallbackSkillQuery.data?.content?.trim()) return fallbackSkillQuery.data.content;
    return localizedDescription;
  }, [activeDoc?.content, fallbackSkillQuery.data?.content, localizedDescription]);

  const level = effectiveRiskLevel(detail);
  const perms = [
    ...PERMISSION_ORDER.filter((k) => detail.permissions?.includes(k)),
    ...(detail.permissions ?? []).filter((k) => !(PERMISSION_ORDER as readonly string[]).includes(k)),
  ];
  const replacedTargets = Array.from(
    new Set((detail.ui?.pages ?? []).map((p) => p.replaces).filter((r): r is string => Boolean(r))),
  );

  const hooks = detail.hooks ?? [];
  const hookHasFailures = hooks.some((h) => h.failures > 0 || Boolean(h.lastError));
  const totalRules =
    detail.standaloneRules.length +
    detail.automationGroups.reduce((sum, g) => sum + g.rules.length, 0);

  const includeItems: {
    key: string;
    Icon: typeof LayoutDashboard;
    text: string;
    sub?: string;
    bad?: boolean;
    onClick: () => void;
  }[] = [];

  if (detail.ui?.pages?.length) {
    includeItems.push({
      key: "pages",
      Icon: LayoutDashboard,
      text: formatMessage(pt("ContentsPages"), { count: detail.ui.pages.length }),
      sub: detail.ui.pages
        .map((g) => {
          const title = localizePluginTitle(g.title, g.titles, locale);
          return g.replaces ? `${title} · ${hostPageLabel(g.replaces)}` : title;
        })
        .join("、"),
      onClick: () => onNavigateTab("settings", { at: "places" }),
    });
  }
  if (detail.ui?.panels?.length) {
    includeItems.push({
      key: "panels",
      Icon: PanelRight,
      text: formatMessage(pt("ContentsPanels"), { count: detail.ui.panels.length }),
      sub: detail.ui.panels
        .map((p) => `${localizePluginTitle(p.title, p.titles, locale)} (${slotLabel(p.slot)})`)
        .join("、"),
      onClick: () => onNavigateTab("settings", { at: "places" }),
    });
  }
  const visibleActions = (detail.ui?.actions ?? []).filter((a) => !isDeprecatedActionPlacement(a.placement));
  if (visibleActions.length) {
    includeItems.push({
      key: "actions",
      Icon: MoreHorizontal,
      text: formatMessage(pt("ContentsActions"), { count: visibleActions.length }),
      sub: visibleActions
        .map((a) => `${localizePluginTitle(a.title, a.titles, locale)} (${slotLabel(a.placement)})`)
        .join("、"),
      onClick: () => onNavigateTab("settings", { at: "places" }),
    });
  }
  if (detail.skills.length > 0) {
    includeItems.push({
      key: "skills",
      Icon: BookOpen,
      text: formatMessage(pt("ContentsSkills"), { count: detail.skills.length }),
      sub: detail.skills.map((s) => s.name).join("、"),
      onClick: () => onNavigateTab("skills"),
    });
  }
  if (detail.automationGroups.length > 0) {
    includeItems.push({
      key: "bots",
      Icon: Bot,
      text: formatMessage(pt("ContentsBots"), { count: detail.automationGroups.length }),
      sub: detail.automationGroups.map((g) => g.bot.name).join("、"),
      onClick: () => onNavigateTab("automation"),
    });
  }
  if (totalRules > 0) {
    includeItems.push({
      key: "rules",
      Icon: ListChecks,
      text: formatMessage(pt("ContentsRules"), { count: totalRules }),
      onClick: () => onNavigateTab("automation"),
    });
  }
  if (detail.tools.length > 0) {
    includeItems.push({
      key: "tools",
      Icon: Wrench,
      text: formatMessage(pt("ContentsTools"), { count: detail.tools.length }),
      sub: detail.tools.map((t) => t.name).join("、"),
      onClick: () => onNavigateTab("tools"),
    });
  }
  if (hooks.length > 0) {
    includeItems.push({
      key: "hooks",
      Icon: Route,
      text: formatMessage(pt("ContentsHooks"), {
        moments: hooks.map((h) => hookPointLabel(h.point)).join("、"),
      }),
      sub: hooks.map((h) => h.script).join("、"),
      bad: hookHasFailures,
      onClick: () => onNavigateTab("activity", { view: "hooks" }),
    });
  }
  const templates = detail.templateBindings ?? [];
  if (templates.length > 0) {
    includeItems.push({
      key: "templates",
      Icon: Table2,
      text: formatMessage(pt("ContentsTables"), {
        names: templates.map((t) => t.template.replace(/\.data$/i, "")).join("、"),
      }),
      onClick: () => {
        const first = templates[0];
        if (first?.tableNodeID) onOpenTable(first.tableNodeID);
      },
    });
  }

  const aboutRows: { k: string; v: string; href?: string }[] = [];
  if (detail.author) aboutRows.push({ k: pt("IntroAuthor"), v: detail.author });
  if (detail.homepage) {
    aboutRows.push({
      k: pt("IntroHomepage"),
      v: detail.homepage.replace(/^https?:\/\//, ""),
      href: detail.homepage,
    });
  }
  if (detail.repository) {
    aboutRows.push({
      k: pt("IntroRepository"),
      v: detail.repository.replace(/^https?:\/\//, ""),
      href: detail.repository,
    });
  }
  if (detail.license) aboutRows.push({ k: pt("IntroLicense"), v: detail.license });
  if (detail.engines?.morning) {
    aboutRows.push({ k: pt("IntroCompatibility"), v: `morning ${detail.engines.morning}` });
  }
  if (detail.source?.installedAt) {
    aboutRows.push({ k: pt("IntroInstalledAt"), v: formatDateTime(detail.source.installedAt, true) });
  }

  const externalDomains = configQuery.data?.externalDomains ?? [];
  const scanFindings = detail.scanFindings;
  const hasScanFindings = Array.isArray(scanFindings) && scanFindings.length > 0;
  const hasWarnScanFindings = Array.isArray(scanFindings) && scanFindings.some(isWarningScanFinding);
  const techRows: { k: string; v: string; mono?: boolean; warn?: boolean }[] = [];
  if (detail.source?.spec) {
    techRows.push({ k: pt("ReviewSourceLabel"), v: detail.source.spec, mono: true });
  } else if (detail.devDirectory) {
    techRows.push({ k: pt("ReviewSourceLabel"), v: detail.devDirectory, mono: true });
  }
  if (detail.digest) {
    techRows.push({ k: pt("IntroTechDigest"), v: detail.digest, mono: true });
  }
  if (externalDomains.length > 0) {
    techRows.push({ k: pt("IntroTechDomains"), v: externalDomains.join("、"), mono: true });
  }
  techRows.push({
    k: pt("IntroTechScan"),
    v: scanFindings === undefined
      ? pt("IntroTechScanUnavailable")
      : hasScanFindings
        ? formatMessage(pt("IntroTechScanFindingsCount"), { count: scanFindings.length })
        : pt("IntroTechScanClean"),
    warn: hasWarnScanFindings,
  });

  return (
    <div className="flex flex-wrap items-start gap-8 lg:gap-14">
      <section className="grid min-w-0 flex-[999_1_480px] gap-4">
        {tabOptions.length > 1 && (
          <SegmentedControl<string>
            ariaLabel="Documents"
            value={activeTabValue}
            onChange={setSelectedDoc}
            className="justify-self-start"
            options={tabOptions}
          />
        )}

        <div className="max-w-[720px] min-w-0 text-sm leading-relaxed text-foreground">
          {docsQuery.isPending ? (
            <div className="grid gap-3">
              <Skeleton className="h-6 w-1/2" />
              <Skeleton className="h-4 w-full" />
              <Skeleton className="h-4 w-5/6" />
            </div>
          ) : (
            <Suspense fallback={<Skeleton className="h-32" />}>
              <Markdown text={markdownContent} />
            </Suspense>
          )}
        </div>
      </section>

      <aside
        aria-label={pt("IntroAboutTitle")}
        className="grid min-w-0 flex-[1_1_264px] gap-6"
      >
        <section className="grid gap-1.5">
          <div className="flex items-center gap-2">
            <h2 className="flex-1 text-sm font-semibold text-foreground">{pt("ReviewPermissionsTitle")}</h2>
            <Badge
              tone={level === "elevated" ? "warning" : "neutral"}
              title={riskHint(level)}
              className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal"
            >
              {riskLabel(level)}
            </Badge>
          </div>
          <div className="-mx-2 grid gap-0.5">
            {perms.length === 0 && replacedTargets.length === 0 ? (
              <div className="flex min-h-8 items-center gap-2.5 rounded-control px-2 text-sm text-foreground">
                <Check className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                <span>{pt("PermNone")}</span>
              </div>
            ) : (
              <>
                {perms.map((key) => {
                  const meta = permissionMeta(key);
                  return (
                    <div
                      key={key}
                      title={meta.desc}
                      className="flex min-h-8 items-center gap-2.5 rounded-control px-2 text-sm text-foreground"
                    >
                      <meta.Icon
                        className={cn(
                          "size-4 shrink-0",
                          meta.elevated ? "text-warning" : "text-muted-foreground",
                        )}
                        aria-hidden
                      />
                      <span className="min-w-0 flex-1 truncate">{meta.label}</span>
                    </div>
                  );
                })}
                {replacedTargets.map((target) => (
                  <div
                    key={target}
                    className="flex min-h-8 items-center gap-2.5 rounded-control px-2 text-sm text-foreground"
                  >
                    <LayoutDashboard className="size-4 shrink-0 text-warning" aria-hidden />
                    <span className="min-w-0 flex-1 truncate">
                      {formatMessage(pt("PermReplacesHost"), { target: hostPageLabel(target) })}
                    </span>
                  </div>
                ))}
              </>
            )}
          </div>
        </section>

        {includeItems.length > 0 && (
          <section className="grid gap-1.5">
            <h2 className="text-sm font-semibold text-foreground">{pt("ReviewContentsTitle")}</h2>
            <div className="-mx-2 grid gap-0.5">
              {includeItems.map((item) => (
                <button
                  key={item.key}
                  type="button"
                  title={item.sub}
                  onClick={item.onClick}
                  className="flex min-h-8 w-full items-center gap-2.5 rounded-control px-2 py-1 text-left text-sm text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
                >
                  <item.Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                  <span className="min-w-0 flex-1 wrap-anywhere">{item.text}</span>
                  {item.bad && (
                    <span
                      className="size-1.5 shrink-0 rounded-full bg-destructive"
                      title={pt("HookErrorsDot")}
                    />
                  )}
                  <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                </button>
              ))}
            </div>
          </section>
        )}

        {aboutRows.length > 0 && (
          <section className="grid gap-2">
            <h2 className="text-sm font-semibold text-foreground">{pt("IntroAboutTitle")}</h2>
            <div className="grid gap-2 text-sm">
              {aboutRows.map((row) => (
                <div key={row.k} className="grid grid-cols-[64px_minmax(0,1fr)] gap-2">
                  <span className="text-muted-foreground">{row.k}</span>
                  {row.href ? (
                    <a
                      href={row.href}
                      target="_blank"
                      rel="noreferrer"
                      className="text-foreground underline decoration-input underline-offset-3 hover:decoration-current wrap-anywhere"
                    >
                      {row.v}
                    </a>
                  ) : (
                    <span className="text-foreground wrap-anywhere">{row.v}</span>
                  )}
                </div>
              ))}
            </div>
          </section>
        )}

        <details open={hasWarnScanFindings} className="group">
          <summary className="flex cursor-pointer list-none items-center gap-1.5 text-sm font-semibold text-foreground select-none [&::-webkit-details-marker]:hidden">
            <ChevronRight className="size-3.5 text-muted-foreground transition-transform group-open:rotate-90" />
            {pt("IntroTechInfo")}
          </summary>
          <div className="mt-2.5 grid gap-2 text-sm">
            {techRows.map((row) => (
              <div key={row.k} className="grid grid-cols-[64px_minmax(0,1fr)] gap-2">
                <span className="text-muted-foreground">{row.k}</span>
                <span
                  className={cn(
                    "wrap-anywhere",
                    row.mono && "font-mono text-xs",
                    row.warn ? "text-warning" : "text-foreground",
                  )}
                >
                  {row.v}
                </span>
              </div>
            ))}
            {hasScanFindings && (
              <ul className="mt-1 grid gap-1.5 rounded-card border border-border-subtle bg-card p-2.5 text-xs">
                {scanFindings.map((finding, idx) => (
                  <li key={`${finding.category}:${finding.file}:${finding.line ?? 0}:${idx}`} className="grid gap-0.5">
                    <div className="flex items-center gap-1.5">
                      <Badge
                        tone={isWarningScanFinding(finding) ? "warning" : "neutral"}
                        className="rounded-[4px] border-0 px-1 py-0 text-[10px] font-normal"
                      >
                        {finding.severity}
                      </Badge>
                      <span className="font-mono text-[11px] text-muted-foreground wrap-anywhere">
                        {finding.file}{finding.line ? `:${finding.line}` : ""}
                      </span>
                    </div>
                    <span className="text-foreground wrap-anywhere">{localizeScanFindingMessage(finding.message)}</span>
                  </li>
                ))}
              </ul>
            )}
          </div>
        </details>
      </aside>
    </div>
  );
}
