import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Search, Star, X } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import { Page, PageHeader } from "@/components/layout/page";
import { FilterPill, PluginIconTile, SegmentedControl } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Input } from "@/components/ui/form";
import type { Schemas } from "@/lib/api";
import { adminSettingsQuery } from "@/lib/admin-queries";
import {
  classifyCatalogInstallMatch,
  isIncompatibleMorningVersion,
  parsePluginSourceInput,
} from "@/lib/plugin-helpers";
import { localizePluginText, localizePluginTitle, pluginCatalogQuery, pluginListQuery } from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

type DiscoverCategory = "all" | "channels" | "skills" | "workflow" | "integration" | "other";
type DiscoverSort = "rec" | "hot" | "new";

type CatalogEntry = Schemas["http.PluginCatalogEntryResp"];

function catalogCategoryOf(entry: CatalogEntry): Exclude<DiscoverCategory, "all"> {
  const raw = (entry.category ?? "").trim().toLowerCase();
  if (raw === "channels" || raw === "skills" || raw === "workflow" || raw === "integration") {
    return raw;
  }
  return "other";
}

function updatedTimestampOf(entry: CatalogEntry): number {
  if (!entry.updatedAt) return -1;
  const ms = Date.parse(entry.updatedAt);
  return Number.isFinite(ms) ? ms : -1;
}

export default function PluginsDiscoverPage() {
  const locale = useLocale();
  const navigate = useNavigate();
  const inputRef = useRef<HTMLInputElement>(null);

  const [inputValue, setInputValue] = useState("");
  const [category, setCategory] = useState<DiscoverCategory>("all");
  const [sort, setSort] = useState<DiscoverSort>("rec");

  const catalogQuery = useQuery(pluginCatalogQuery());
  const installedQuery = useQuery(pluginListQuery(true));
  const systemSettingsQuery = useQuery({ ...adminSettingsQuery(), retry: false });
  const currentMorningVersion = systemSettingsQuery.data?.version;

  const installedByName = useMemo(() => {
    const map = new Map<string, Schemas["http.PluginResp"]>();
    for (const pkg of installedQuery.data ?? []) {
      map.set(pkg.name, pkg);
    }
    return map;
  }, [installedQuery.data]);

  const parsed = useMemo(() => parsePluginSourceInput(inputValue), [inputValue]);
  const isSource = parsed.state === "source";
  const isError = parsed.state === "error";
  const isAddressMode = isSource || isError;

  const sourceErrorMessage =
    parsed.state === "error"
      ? parsed.code === "userinfo"
        ? pt("DiscoverErrUserinfo")
        : parsed.code === "single_manifest"
          ? pt("DiscoverErrSingleManifest")
          : pt("DiscoverErrRootWebpage")
      : "";

  const cards = useMemo(() => {
    const entries = catalogQuery.data?.plugins ?? [];
    const searchKeyword = parsed.state === "search" ? parsed.text.toLowerCase() : "";
    const indexed = entries.map((entry, idx) => ({ entry, idx, cat: catalogCategoryOf(entry) }));
    const filtered = indexed.filter(({ entry, cat }) => {
      if (category !== "all" && cat !== category) return false;
      if (!searchKeyword) return true;
      return [
        entry.name,
        entry.title ?? "",
        ...Object.values(entry.titles ?? {}),
        entry.description ?? "",
        ...Object.values(entry.descriptions ?? {}),
        entry.author ?? "",
        entry.repo ?? "",
        entry.category ?? "",
        ...(entry.keywords ?? []),
      ].some((v) => v.toLowerCase().includes(searchKeyword));
    });
    filtered.sort((a, b) => {
      if (sort === "hot") return (b.entry.stars ?? -1) - (a.entry.stars ?? -1);
      if (sort === "new") {
        const diff = updatedTimestampOf(b.entry) - updatedTimestampOf(a.entry);
        return diff !== 0 ? diff : a.idx - b.idx;
      }
      return a.idx - b.idx;
    });
    return filtered;
  }, [catalogQuery.data?.plugins, parsed, category, sort]);

  const handlePrimaryAction = () => {
    if (isError) return;
    if (isSource) {
      void navigate({
        to: "/settings/plugins/review",
        search: { source: parsed.text },
      });
      return;
    }
    if (inputValue.trim()) {
      setCategory("all");
    }
    inputRef.current?.focus();
  };

  return (
    <Page width="settings">
      <PageHeader title={pt("NavDiscover")} />

      <div className="grid max-w-[1080px] gap-5">
        <div className="grid gap-1.5">
          <div className="relative">
            <Search
              className="pointer-events-none absolute top-1/2 left-3.5 size-4 -translate-y-1/2 text-faint"
              aria-hidden
            />
            <Input
              ref={inputRef}
              aria-label={pt("DiscoverInputLabel")}
              aria-invalid={isError || undefined}
              placeholder={pt("DiscoverInputPlaceholder")}
              value={inputValue}
              onChange={(e) => setInputValue(e.target.value)}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="off"
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.nativeEvent.isComposing) {
                  e.preventDefault();
                  handlePrimaryAction();
                }
              }}
              className="h-11 rounded-[10px] pr-[124px] pl-10 text-sm"
            />
            <div className="absolute top-1/2 right-1.5 flex -translate-y-1/2 items-center gap-1">
              {inputValue && (
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={pt("Clear")}
                  onClick={() => {
                    setInputValue("");
                    inputRef.current?.focus();
                  }}
                >
                  <X className="size-3.5" />
                </Button>
              )}
              <Button
                variant={isAddressMode ? "default" : "outline"}
                disabled={isError}
                onClick={handlePrimaryAction}
                className="min-w-[72px]"
              >
                {isAddressMode ? pt("Install") : pt("SearchAction")}
              </Button>
            </div>
          </div>

          {sourceErrorMessage && (
            <p role="alert" className="pl-3.5 text-xs text-destructive">
              {sourceErrorMessage}
            </p>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div className="flex flex-wrap items-center gap-0.5" role="group" aria-label={pt("DiscoverCatAll")}>
            {(
              [
                ["all", pt("DiscoverCatAll")],
                ["channels", pt("DiscoverCatChannels")],
                ["skills", pt("DiscoverCatSkills")],
                ["workflow", pt("DiscoverCatWorkflow")],
                ["integration", pt("DiscoverCatIntegration")],
                ["other", pt("DiscoverCatOther")],
              ] as const
            ).map(([key, label]) => (
              <FilterPill key={key} active={category === key} onClick={() => setCategory(key)}>
                {label}
              </FilterPill>
            ))}
          </div>

          <span className="flex-1" />

          <SegmentedControl<DiscoverSort>
            ariaLabel={pt("DiscoverSortRec")}
            value={sort}
            onChange={setSort}
            options={[
              { value: "rec", label: pt("DiscoverSortRec") },
              { value: "hot", label: pt("DiscoverSortHot") },
              { value: "new", label: pt("DiscoverSortNew") },
            ]}
          />
        </div>

        {catalogQuery.isPending ? (
          <div className="grid gap-3 sm:grid-cols-2">
            <Skeleton className="h-28 rounded-card" />
            <Skeleton className="h-28 rounded-card" />
            <Skeleton className="h-28 rounded-card" />
            <Skeleton className="h-28 rounded-card" />
          </div>
        ) : catalogQuery.isError ? (
          <LoadError resource="plugins" error={catalogQuery.error} onRetry={() => void catalogQuery.refetch()} />
        ) : catalogQuery.data?.disabled ? (
          <div className="py-12 text-center text-sm text-muted-foreground">{pt("DiscoverCatalogDisabled")}</div>
        ) : (catalogQuery.data?.plugins ?? []).length === 0 && category === "all" && parsed.state !== "search" ? (
          <div className="py-12 text-center text-sm text-muted-foreground">{pt("DiscoverEmptyCatalog")}</div>
        ) : cards.length === 0 ? (
          <div className="py-12 text-center text-sm text-muted-foreground">{pt("DiscoverNoMatches")}</div>
        ) : (
          <div className="grid gap-3 [grid-template-columns:repeat(auto-fill,minmax(min(360px,100%),1fr))]">
            {cards.map(({ entry }, idx) => {
              const installed = installedByName.get(entry.name);
              const match = classifyCatalogInstallMatch(installed, entry.spec);
              const isSameSourceInstalled = match === "installed";
              const isLocalOrDevInstalled = match === "local_or_dev";
              const isCrossSourceConflict = match === "source_conflict";
              const localOrDevBadgeLabel =
                installed?.builtin || installed?.origin === "builtin"
                  ? pt("OriginBuiltin")
                  : installed?.origin === "dev"
                    ? pt("OriginDev")
                    : pt("DiscoverInstalledLocalBadge");
              const cardTitle = localizePluginTitle(
                entry.title || (isSameSourceInstalled ? installed?.title : undefined) || entry.name,
                entry.titles ?? (isSameSourceInstalled ? installed?.titles : undefined),
                locale,
              );
              const cardDescription = localizePluginText(
                entry.description || (isSameSourceInstalled ? installed?.description : undefined) || "",
                entry.descriptions ?? (isSameSourceInstalled ? installed?.descriptions : undefined),
                locale,
              );
              const cardIcon = entry.icon ?? (isSameSourceInstalled ? installed?.icon : undefined);
              const incompatible = isIncompatibleMorningVersion(
                entry.engines?.morning,
                currentMorningVersion,
              );
              const minVersion = entry.engines?.morning?.replace(/^>=\s*/, "") ?? "";
              return (
                <button
                  key={entry.name}
                  type="button"
                  onClick={() => {
                    if ((isSameSourceInstalled || isLocalOrDevInstalled) && installed) {
                      void navigate({
                        to: "/settings/plugins/installed/$name",
                        params: { name: installed.name },
                        search: {},
                      });
                    } else {
                      void navigate({
                        to: "/settings/plugins/review",
                        search: { source: entry.spec, name: entry.name },
                      });
                    }
                  }}
                  className={cn(
                    "flex flex-col gap-2.5 rounded-card border border-border bg-card p-4 text-left transition-[border-color,box-shadow] outline-none",
                    "hover:border-input hover:shadow-md focus-visible:ring-2 focus-visible:ring-ring",
                  )}
                >
                  <div className="flex w-full items-start gap-3">
                    <PluginIconTile name={entry.name} icon={cardIcon} size="lg" />
                    <div className="grid min-w-0 flex-1 gap-0.5">
                      <div className="flex items-center gap-1.5">
                        {sort === "hot" && Boolean(entry.stars) && (
                          <span className="text-xs font-semibold tabular text-muted-foreground">{idx + 1}</span>
                        )}
                        <span className="truncate text-sm font-semibold text-foreground">{cardTitle}</span>
                        {entry.official && (
                          <Badge tone="primary" className="shrink-0 rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                            {pt("DiscoverOfficialBadge")}
                          </Badge>
                        )}
                      </div>
                      {cardDescription && (
                        <span className="line-clamp-2 text-xs text-muted-foreground">{cardDescription}</span>
                      )}
                    </div>
                    <div className="flex shrink-0 items-center gap-1.5">
                      {incompatible && minVersion && (
                        <Badge tone="warning" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          {formatMessage(pt("DiscoverRequiresMorning"), { version: minVersion })}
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

                  <div className="flex flex-wrap items-center gap-x-3.5 gap-y-1 pl-[52px] text-xs text-muted-foreground">
                    {entry.stars !== undefined && entry.stars > 0 && (
                      <span className="inline-flex items-center gap-1 tabular">
                        <Star className="size-3" aria-hidden />
                        {entry.stars.toLocaleString("en-US")}
                      </span>
                    )}
                    {entry.version && <span className="font-mono">{entry.version}</span>}
                    {entry.author && <span className="truncate">{entry.author}</span>}
                    {entry.updatedAt && <span className="tabular">{entry.updatedAt.slice(0, 10)}</span>}
                    {entry.repo && <span className="truncate">{entry.repo.replace(/^https?:\/\//, "")}</span>}
                  </div>
                </button>
              );
            })}
          </div>
        )}
      </div>
    </Page>
  );
}
