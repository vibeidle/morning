import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, GripVertical } from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { Page, PageHeader } from "@/components/layout/page";
import { hostPageLabel, PluginIconTile } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { sortSidebarItems, type PluginPackage } from "@/lib/plugin-helpers";
import {
  groupAllReplacementCandidates,
  isNativeReplacementSelected,
  NATIVE_REPLACEMENT_SENTINEL,
  patchReplacementOrder,
} from "@/lib/plugin-replacements";
import {
  isPagePinned,
  localizePluginTitle,
  pluginKeys,
  pluginListQuery,
  pluginSettingsQuery,
} from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

type SidebarPageEntry = {
  key: string;
  pluginName: string;
  pageID: string;
  title: string;
  pkg: PluginPackage;
  pinned: boolean;
};

export default function PluginsGlobalSettingsPage() {
  const locale = useLocale();
  const queryClient = useQueryClient();

  const [dragKey, setDragKey] = useState("");
  const [overKey, setOverKey] = useState("");
  const [busyKey, setBusyKey] = useState("");

  const settingsQuery = useQuery(pluginSettingsQuery());
  const listQuery = useQuery(pluginListQuery(true));

  const settings = settingsQuery.data;
  const allPackages = listQuery.data ?? [];

  const sidebarPages = useMemo<SidebarPageEntry[]>(() => {
    const raw: SidebarPageEntry[] = [];
    for (const pkg of allPackages) {
      if (pkg.approvalRequired || pkg.loadError) continue;
      for (const page of pkg.ui?.pages ?? []) {
        if (page.replaces) continue;
        raw.push({
          key: `${pkg.name}/${page.id}`,
          pluginName: pkg.name,
          pageID: page.id,
          title: localizePluginTitle(page.title, page.titles, locale),
          pkg,
          pinned: isPagePinned(pkg, page.id),
        });
      }
    }
    return sortSidebarItems(raw, settings?.sidebarOrder);
  }, [allPackages, locale, settings?.sidebarOrder]);

  const replacementGroups = useMemo(() => {
    const groups = groupAllReplacementCandidates(
      allPackages,
      locale,
      true,
      settings?.replacementOrder,
    );
    return groups;
  }, [allPackages, locale, settings?.replacementOrder]);

  const patchSettings = async (patch: Record<string, unknown>, toastMsg?: string) => {
    try {
      const updated = await unwrap<Schemas["http.PluginSettingsResp"]>(
        client.PATCH("/api/v1/plugin-settings", { body: patch }),
      );
      queryClient.setQueryData(pluginKeys.settings(), updated);
      await queryClient.invalidateQueries({ queryKey: pluginKeys.viewCatalogFull() });
      if (toastMsg) toast.success(toastMsg);
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const reorderSidebar = async (keys: string[]) => {
    await patchSettings({ sidebarOrder: keys });
  };

  const handleMoveSidebar = (key: string, delta: -1 | 1) => {
    const keys = sidebarPages.map((p) => p.key);
    const idx = keys.indexOf(key);
    const nextIdx = idx + delta;
    if (idx < 0 || nextIdx < 0 || nextIdx >= keys.length) return;
    const next = [...keys];
    [next[idx], next[nextIdx]] = [next[nextIdx]!, next[idx]!];
    void reorderSidebar(next);
  };

  const handleDropSidebar = (fromKey: string, ontoKey: string) => {
    if (!fromKey || fromKey === ontoKey) return;
    const keys = sidebarPages.map((p) => p.key);
    const fromIdx = keys.indexOf(fromKey);
    const ontoIdx = keys.indexOf(ontoKey);
    if (fromIdx < 0 || ontoIdx < 0) return;
    const next = [...keys];
    const [moved] = next.splice(fromIdx, 1);
    next.splice(ontoIdx, 0, moved!);
    void reorderSidebar(next);
  };

  const handleTogglePin = async (entry: SidebarPageEntry) => {
    if (busyKey) return;
    setBusyKey(entry.key);
    try {
      const current = entry.pkg.pinnedPages ?? [];
      const next = entry.pinned
        ? current.filter((id) => id !== entry.pageID)
        : [...current, entry.pageID];
      await unwrap(
        client.PUT("/api/v1/plugins/{name}/pin", {
          params: { path: { name: entry.pluginName } },
          body: { pinnedPages: next },
        }),
      );
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: pluginKeys.all() }),
        queryClient.invalidateQueries({ queryKey: pluginKeys.viewCatalogFull() }),
      ]);
      toast.success(
        formatMessage(pt(entry.pinned ? "SettingsUnpinnedToast" : "SettingsPinnedToast"), {
          name: entry.title,
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyKey("");
    }
  };

  const handlePickReplacement = async (target: string, pluginName: string, orderedPluginNames: string[], label: string) => {
    try {
      const next = [pluginName, ...orderedPluginNames.filter((n) => n !== pluginName)];
      await patchReplacementOrder(queryClient, target, next);
      toast.success(
        formatMessage(pt("SettingsReplacedToast"), {
          target: hostPageLabel(target),
          name: label,
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const handlePickNativeReplacement = async (target: string) => {
    try {
      await patchReplacementOrder(queryClient, target, [NATIVE_REPLACEMENT_SENTINEL]);
      toast.success(
        formatMessage(pt("SettingsReplacementNativeToast"), {
          target: hostPageLabel(target),
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const handleResetReplacement = async (target: string) => {
    try {
      await patchReplacementOrder(queryClient, target, null);
      toast.success(
        formatMessage(pt("SettingsReplacementClearedToast"), {
          target: hostPageLabel(target),
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const isLoading = settingsQuery.isPending || listQuery.isPending;
  const loadErr = settingsQuery.error ?? listQuery.error;

  return (
    <Page width="settings">
      <PageHeader title={pt("NavGlobalSettings")} />

      {isLoading ? (
        <div className="grid max-w-[848px] gap-6">
          <Skeleton className="h-44 rounded-card" />
          <Skeleton className="h-32 rounded-card" />
          <Skeleton className="h-28 rounded-card" />
        </div>
      ) : loadErr ? (
        <LoadError
          resource="plugins"
          error={loadErr}
          onRetry={() => {
            void settingsQuery.refetch();
            void listQuery.refetch();
          }}
        />
      ) : (
        <div className="grid max-w-[848px] gap-7">
          <section className="grid gap-2.5">
            <h2 className="text-sm font-semibold text-foreground">{pt("GlobalPrimaryMenuTitle")}</h2>
            <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
              {sidebarPages.length === 0 ? (
                <div className="px-4 py-3 text-sm text-muted-foreground">
                  {pt("GlobalPrimaryMenuEmpty")}
                </div>
              ) : (
                sidebarPages.map((entry, idx) => (
                  <div
                    key={entry.key}
                    draggable
                    onDragStart={(e) => {
                      e.dataTransfer.effectAllowed = "move";
                      e.dataTransfer.setData("text/plain", entry.key);
                      setDragKey(entry.key);
                    }}
                    onDragOver={(e) => {
                      e.preventDefault();
                      if (overKey !== entry.key) setOverKey(entry.key);
                    }}
                    onDrop={(e) => {
                      e.preventDefault();
                      handleDropSidebar(dragKey, entry.key);
                      setDragKey("");
                      setOverKey("");
                    }}
                    onDragEnd={() => {
                      setDragKey("");
                      setOverKey("");
                    }}
                    className={cn(
                      "flex flex-wrap items-center gap-3 px-4 py-2.5 transition-colors",
                      dragKey === entry.key && "opacity-50",
                      overKey === entry.key && dragKey !== entry.key && "bg-hover shadow-[inset_0_2px_0_var(--foreground)]",
                    )}
                  >
                    <GripVertical className="size-4 shrink-0 cursor-grab text-faint active:cursor-grabbing" aria-hidden />
                    <PluginIconTile name={entry.pluginName} icon={entry.pkg.icon} size="sm" />
                    <span title={entry.pluginName} className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">
                      {entry.title}
                    </span>
                    <div className="flex items-center gap-1">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        disabled={idx === 0}
                        aria-label={formatMessage(pt("GlobalMoveUp"), { name: entry.title })}
                        onClick={() => handleMoveSidebar(entry.key, -1)}
                      >
                        <ArrowUp className="size-3.5" />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        disabled={idx === sidebarPages.length - 1}
                        aria-label={formatMessage(pt("GlobalMoveDown"), { name: entry.title })}
                        onClick={() => handleMoveSidebar(entry.key, 1)}
                      >
                        <ArrowDown className="size-3.5" />
                      </Button>
                    </div>
                    <Switch
                      checked={entry.pinned}
                      disabled={busyKey === entry.key}
                      aria-label={formatMessage(pt("ShowInPrimaryMenuLabel"), { name: entry.title })}
                      onCheckedChange={() => void handleTogglePin(entry)}
                    />
                  </div>
                ))
              )}

              <div className="flex min-h-12 items-center gap-3 px-4 py-2.5">
                <span className="flex-1 text-sm text-foreground">{pt("GlobalAutoPinNew")}</span>
                <Switch
                  checked={settings?.pinNewPagesDefault ?? true}
                  aria-label={pt("GlobalAutoPinNew")}
                  onCheckedChange={(checked) =>
                    void patchSettings({ pinNewPagesDefault: checked }, pt("GlobalSettingsSaved"))
                  }
                />
              </div>
            </div>
          </section>

          {replacementGroups.map((group) => {
            const targetTitle =
              group.target === "workspace"
                ? pt("GlobalLibraryPageTitle")
                : formatMessage(pt("GlobalReplacementTargetTitle"), {
                    target: hostPageLabel(group.target),
                  });
            const pluginNames = group.candidates.map((c) => c.pluginName);
            const nativeSelected = isNativeReplacementSelected(group.target, settings?.replacementOrder);
            const activePlugin = nativeSelected ? NATIVE_REPLACEMENT_SENTINEL : (group.candidates[0]?.pluginName ?? "");
            const hasExplicitOrder = Boolean(settings?.replacementOrder?.[group.target]?.length);
            const nativeLabel = formatMessage(pt("GlobalNativeOption"), {
              target: hostPageLabel(group.target),
            });

            return (
              <section key={group.target} className="grid gap-2.5">
                <div className="flex items-center justify-between gap-2">
                  <h2 className="text-sm font-semibold text-foreground">{targetTitle}</h2>
                  {hasExplicitOrder && (
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => void handleResetReplacement(group.target)}
                      className="h-7 text-xs text-muted-foreground"
                    >
                      {pt("GlobalResetOrder")}
                    </Button>
                  )}
                </div>
                <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
                  <div className="flex min-h-11 items-center gap-3 px-4 py-2.5">
                    <label className="flex min-w-0 flex-1 cursor-pointer items-center gap-3">
                      <input
                        type="radio"
                        name={`rep-${group.target}`}
                        checked={nativeSelected}
                        onChange={() => void handlePickNativeReplacement(group.target)}
                        className="size-4 shrink-0 accent-primary"
                      />
                      <span className="min-w-0 flex-1 truncate text-sm text-foreground">
                        {nativeLabel}
                      </span>
                      <span className="truncate text-xs text-muted-foreground">
                        {pt("GlobalNativeHint")}
                      </span>
                    </label>
                  </div>
                  {group.candidates.map((candidate, idx) => {
                    const selected = candidate.pluginName === activePlugin;
                    return (
                      <div key={candidate.key} className="flex min-h-11 items-center gap-3 px-4 py-2.5">
                        <label className="flex min-w-0 flex-1 cursor-pointer items-center gap-3">
                          <input
                            type="radio"
                            name={`rep-${group.target}`}
                            checked={selected}
                            onChange={() =>
                              void handlePickReplacement(
                                group.target,
                                candidate.pluginName,
                                pluginNames,
                                candidate.title,
                              )
                            }
                            className="size-4 shrink-0 accent-primary"
                          />
                          <span className="min-w-0 flex-1 truncate text-sm text-foreground">
                            {candidate.title}
                          </span>
                          <span className="truncate font-mono text-xs text-muted-foreground">
                            {candidate.pluginName}
                          </span>
                        </label>
                        {group.candidates.length > 1 && (
                          <div className="flex items-center gap-1">
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              disabled={idx === 0}
                              aria-label={formatMessage(pt("GlobalMoveUp"), { name: candidate.title })}
                              onClick={() => {
                                const next = [...pluginNames];
                                [next[idx - 1], next[idx]] = [next[idx]!, next[idx - 1]!];
                                void patchReplacementOrder(queryClient, group.target, next);
                              }}
                            >
                              <ArrowUp className="size-3.5" />
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              disabled={idx === group.candidates.length - 1}
                              aria-label={formatMessage(pt("GlobalMoveDown"), { name: candidate.title })}
                              onClick={() => {
                                const next = [...pluginNames];
                                [next[idx], next[idx + 1]] = [next[idx + 1]!, next[idx]!];
                                void patchReplacementOrder(queryClient, group.target, next);
                              }}
                            >
                              <ArrowDown className="size-3.5" />
                            </Button>
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>
              </section>
            );
          })}

          <section className="grid gap-2.5">
            <h2 className="text-sm font-semibold text-foreground">{pt("GlobalUpdatesTitle")}</h2>
            <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
              <div className="flex min-h-12 items-center gap-3 px-4 py-2.5">
                <span className="flex-1 text-sm text-foreground">{pt("GlobalCheckUpdates")}</span>
                <Switch
                  checked={settings?.checkUpdatesEnabled ?? true}
                  aria-label={pt("GlobalCheckUpdates")}
                  onCheckedChange={(checked) =>
                    void patchSettings({ checkUpdatesEnabled: checked }, pt("GlobalSettingsSaved"))
                  }
                />
              </div>
              <div className="flex min-h-12 items-center gap-3 px-4 py-2.5">
                <span className="flex-1 text-sm text-foreground">{pt("GlobalAutoInstallUpdates")}</span>
                <Switch
                  checked={(settings?.checkUpdatesEnabled ?? true) && settings?.defaultAutoUpdate === "auto"}
                  disabled={!(settings?.checkUpdatesEnabled ?? true)}
                  aria-label={pt("GlobalAutoInstallUpdates")}
                  onCheckedChange={(checked) =>
                    void patchSettings(
                      { defaultAutoUpdate: checked ? "auto" : "manual" },
                      pt("GlobalSettingsSaved"),
                    )
                  }
                />
              </div>
            </div>
          </section>
        </div>
      )}
    </Page>
  );
}
