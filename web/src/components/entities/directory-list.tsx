import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  Pin,
  Search,
  Sparkles,
  Tag,
  Users,
  X,
} from "lucide-react";
import { useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { LoadMore, Th } from "@/components/common";
import { DirectoryRail } from "@/components/entities/directory-rail";
import { MatchBadge, TagPill } from "@/components/entities/entity-ui";
import { MergeReviewPanel } from "@/components/entities/merge-review-panel";
import { QuickPeekDrawer } from "@/components/entities/quick-peek-drawer";
import { PageHeader } from "@/components/layout/app-layout";
import { RegisterSubnavToggleContext } from "@/components/layout/page";
import { duplicateTitles } from "@/components/object-list";
import { SourceAvatar } from "@/components/source-avatar";
import { Button } from "@/components/ui/button";
import { EmptyState, LoadError, Skeleton, Timestamp } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type AnnotateIdentitiesResp,
  type Channel,
  type DirectoryItem,
  type DirectoryPage,
  type DirectorySummary,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import {
  archiveReasonLabel,
  entityKeys,
  formatDirectoryChannelContext,
  invalidateEntityQueries,
  type ArchiveReason,
  type DirectorySort,
  type DirectoryView,
} from "@/lib/entities";
import { isPrimaryModifier } from "@/lib/platform";
import { compact, useCursorList } from "@/lib/query";
import { cn } from "@/lib/utils";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function isEditableElement(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  return (
    tag === "INPUT" ||
    tag === "TEXTAREA" ||
    tag === "SELECT" ||
    target.isContentEditable ||
    Boolean(target.closest("[contenteditable='true'], .ProseMirror"))
  );
}

function formatRegion(item: Pick<DirectoryItem, "country" | "province" | "city">): string {
  return [item.country, item.province, item.city]
    .map((part) => part?.trim())
    .filter(Boolean)
    .join(" · ");
}

export type EntitiesWorkbenchState = {
  railOpen: boolean;
  view: DirectoryView;
  channelFilter: string;
  morningFilter: string;
  archiveReason: ArchiveReason | "";
  selectedLabels: string[];
  keyword: string;
  sort: DirectorySort;
};

const ENTITIES_RAIL_STORAGE_KEY = "morning-entities-rail-open";
const ENTITIES_SUBNAV_MEDIA_QUERY = "(min-width: 960px)";

function readStoredEntitiesRailOpen(): boolean {
  try {
    return localStorage.getItem(ENTITIES_RAIL_STORAGE_KEY) !== "false";
  } catch {
    return true;
  }
}

function writeStoredEntitiesRailOpen(open: boolean) {
  try {
    localStorage.setItem(ENTITIES_RAIL_STORAGE_KEY, String(open));
  } catch {
    return;
  }
}

function isEntitiesSubnavWide(): boolean {
  return typeof window !== "undefined" ? Boolean(window.matchMedia?.(ENTITIES_SUBNAV_MEDIA_QUERY).matches) : true;
}

function subscribeEntitiesSubnavWide(onChange: () => void): () => void {
  const media = typeof window !== "undefined" ? window.matchMedia?.(ENTITIES_SUBNAV_MEDIA_QUERY) : undefined;
  media?.addEventListener("change", onChange);
  return () => media?.removeEventListener("change", onChange);
}

export function createInitialWorkbenchState(): EntitiesWorkbenchState {
  return {
    railOpen: readStoredEntitiesRailOpen(),
    view: "all",
    channelFilter: "",
    morningFilter: "",
    archiveReason: "",
    selectedLabels: [],
    keyword: "",
    sort: "activity",
  };
}

function buildBatchAnalyzePrompt(items: DirectoryItem[], context: string): string {
  const capped = items.slice(0, 100);
  const intro = formatMessage(entitiesText.batchAnalyzePromptIntro, {
    count: capped.length,
    context,
  });
  const lines = capped.map(
    (item) => `- ${item.name || item.sourceID} (channelID: ${item.channelID}, sessionID: ${item.sourceID})`,
  );
  return `${intro}\n\n${lines.join("\n")}`;
}

function isInteractiveKeyTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return Boolean(
    target.closest(
      'button, a[href], summary, [role="button"], [role="menuitem"], [role="menuitemcheckbox"], [role="menuitemradio"], [role="option"], [role="tab"], [role="link"], [role="checkbox"], [role="switch"]',
    ),
  );
}

/** EntitiesWorkbench renders the V3 Neon two-pane People & Groups directory with rail, keyboard navigation, and Space quick peek. */
export function EntitiesWorkbench({
  channels,
  isAdmin,
  onOpenEntity,
  workbenchState,
  onChangeWorkbenchState,
}: {
  channels?: readonly Channel[];
  isAdmin: boolean;
  onOpenEntity: (uri: string, visibleURIs: string[]) => void;
  workbenchState: EntitiesWorkbenchState;
  onChangeWorkbenchState: (
    updater: (prev: EntitiesWorkbenchState) => EntitiesWorkbenchState,
  ) => void;
}) {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const registerSubnav = useContext(RegisterSubnavToggleContext);

  const state = workbenchState;
  const updateState = onChangeWorkbenchState;

  const { railOpen, view, channelFilter, morningFilter, archiveReason, selectedLabels, keyword, sort } = state;
  const isWide = useSyncExternalStore(subscribeEntitiesSubnavWide, isEntitiesSubnavWide, () => true);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [debouncedKeyword, setDebouncedKeyword] = useState(() => keyword.trim());
  const [cursorIndex, setCursorIndex] = useState(0);
  const [selectedURIs, setSelectedURIs] = useState<Set<string>>(() => new Set());
  const [peekURI, setPeekURI] = useState<string | null>(null);
  const [showBatchLabel, setShowBatchLabel] = useState(false);
  const [batchLabelDraft, setBatchLabelDraft] = useState("");

  const searchInputRef = useRef<HTMLInputElement>(null);

  const closeDrawer = useCallback(() => setDrawerOpen(false), []);

  useEffect(() => {
    if (isWide) setDrawerOpen(false);
  }, [isWide]);

  const toggleRail = useCallback(() => {
    if (isEntitiesSubnavWide()) {
      updateState((prev) => {
        const next = !prev.railOpen;
        writeStoredEntitiesRailOpen(next);
        return { ...prev, railOpen: next };
      });
    } else {
      setDrawerOpen((prev) => !prev);
    }
  }, [updateState]);

  const subnavOpen = isWide ? railOpen : drawerOpen;
  const subnavControl = useMemo(
    () => ({
      label: () => (subnavOpen ? entitiesText.collapseSidebar : entitiesText.expandSidebar),
      open: subnavOpen,
      toggle: toggleRail,
      closeDrawer,
    }),
    [subnavOpen, toggleRail, closeDrawer],
  );

  useEffect(() => {
    registerSubnav(subnavControl);
    return () => registerSubnav(undefined);
  }, [registerSubnav, subnavControl]);

  useEffect(() => {
    const onShortcut = (event: KeyboardEvent) => {
      if (!isPrimaryModifier(event) || !event.shiftKey || event.altKey || event.isComposing) return;
      if (event.code !== "Backslash" && event.key !== "\\" && event.key !== "|") return;
      event.preventDefault();
      toggleRail();
    };
    window.addEventListener("keydown", onShortcut);
    return () => window.removeEventListener("keydown", onShortcut);
  }, [toggleRail]);

  useEffect(() => {
    const trimmed = keyword.trim();
    if (!trimmed) {
      setDebouncedKeyword("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedKeyword(trimmed), 160);
    return () => window.clearTimeout(timer);
  }, [keyword]);

  const summaryQuery = useQuery({
    queryKey: entityKeys.summary(true, true),
    staleTime: 20_000,
    retry: false,
    queryFn: () =>
      unwrap<DirectorySummary>(
        client.GET("/api/v1/directory/summary", {
          params: { query: { collapsePersons: true, includeMembers: true } },
        }),
      ),
  });

  const labelsKey = selectedLabels.join("\0");
  const includeMembersParam = view === "all" || view === "contact" ? true : undefined;

  const activeArchiveReason = view === "archived" ? archiveReason : "";

  const list = useCursorList<DirectoryItem>(
    entityKeys.directory({
      view,
      channelID: channelFilter,
      morningID: morningFilter,
      archiveReason: activeArchiveReason,
      keyword: debouncedKeyword,
      labelsKey,
      sort,
      collapsePersons: true,
    }),
    (after) =>
      unwrap<DirectoryPage>(
        client.GET("/api/v1/directory", {
          params: {
            query: compact({
              after,
              limit: 100,
              collapsePersons: true,
              sort,
              kind: view === "contact" || view === "group" ? view : undefined,
              friendsOnly: view === "friends" ? true : undefined,
              recorded: view === "recorded" ? true : undefined,
              archived: view === "archived" ? true : undefined,
              channelID: channelFilter || undefined,
              morningID: morningFilter || undefined,
              archiveReason: activeArchiveReason || undefined,
              keyword: debouncedKeyword || undefined,
              labels: selectedLabels.length > 0 ? selectedLabels : undefined,
              includeMembers: includeMembersParam,
            }),
          },
        }),
      ),
    { enabled: view !== "merge" },
  );

  const items = list.items;
  const clampedCursor = items.length > 0 ? Math.min(cursorIndex, items.length - 1) : -1;

  const batchLabelMutation = useMutation({
    mutationFn: ({ uris, label }: { uris: string[]; label: string }) =>
      unwrap<AnnotateIdentitiesResp>(
        client.POST("/api/v1/identities/annotate", {
          body: { uris, addLabels: [label], scope: "all" },
        }),
      ),
    onSuccess: (_data, vars) => {
      invalidateEntityQueries(queryClient, vars.uris);
      setSelectedURIs(new Set());
      setShowBatchLabel(false);
      setBatchLabelDraft("");
      toast.success(formatMessage(entitiesText.batchLabelAdded, { count: vars.uris.length }));
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.metaKey || event.ctrlKey || event.altKey) return;

      if (event.key === "Escape") {
        if (drawerOpen) {
          event.preventDefault();
          setDrawerOpen(false);
          return;
        }
        if (peekURI) {
          event.preventDefault();
          setPeekURI(null);
          return;
        }
        if (selectedURIs.size > 0) {
          event.preventDefault();
          setSelectedURIs(new Set());
        }
        return;
      }

      if (event.key === "[" && !isEditableElement(event.target)) {
        const hasOtherDialog = Array.from(
          document.querySelectorAll('[role="dialog"], [role="alertdialog"]'),
        ).some((el) => !el.hasAttribute("data-directory-rail-drawer"));
        if (!hasOtherDialog && !peekURI) {
          event.preventDefault();
          toggleRail();
          return;
        }
      }

      if (drawerOpen) return;
      if (
        document.querySelector(
          '[role="dialog"], [role="alertdialog"], [aria-modal="true"], [data-state="open"][role="menu"], [data-state="open"][role="listbox"]',
        )
      ) {
        return;
      }
      if (isEditableElement(event.target)) return;
      if ((event.key === "Enter" || event.key === " ") && isInteractiveKeyTarget(event.target)) return;

      if (event.key === "/") {
        event.preventDefault();
        searchInputRef.current?.focus();
        return;
      }
      if (view === "merge" || items.length === 0) return;

      if (event.key === "ArrowDown" || event.key === "j") {
        event.preventDefault();
        if (document.activeElement instanceof HTMLElement && isInteractiveKeyTarget(document.activeElement)) {
          document.activeElement.blur();
        }
        setCursorIndex((prev) => Math.min(items.length - 1, prev + 1));
      } else if (event.key === "ArrowUp" || event.key === "k") {
        event.preventDefault();
        if (document.activeElement instanceof HTMLElement && isInteractiveKeyTarget(document.activeElement)) {
          document.activeElement.blur();
        }
        setCursorIndex((prev) => Math.max(0, prev - 1));
      } else if (event.key === " " && clampedCursor >= 0) {
        event.preventDefault();
        const target = items[clampedCursor];
        if (target) {
          setPeekURI((curr) => (curr === target.identityURI ? null : target.identityURI));
        }
      } else if (event.key === "Enter" && clampedCursor >= 0) {
        event.preventDefault();
        const target = items[clampedCursor];
        if (target) {
          setPeekURI(null);
          onOpenEntity(
            target.identityURI,
            items.map((entry) => entry.identityURI),
          );
        }
      } else if (event.key === "x" && clampedCursor >= 0) {
        event.preventDefault();
        const target = items[clampedCursor];
        if (target) {
          setSelectedURIs((prev) => {
            const next = new Set(prev);
            if (next.has(target.identityURI)) next.delete(target.identityURI);
            else next.add(target.identityURI);
            return next;
          });
        }
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [view, items, clampedCursor, drawerOpen, peekURI, selectedURIs.size, onOpenEntity, toggleRail]);

  const duplicates = duplicateTitles(items.map((item) => item.name || entitiesText.unknownName));

  const toggleLabel = (label: string) => {
    updateState((prev) => ({
      ...prev,
      selectedLabels: prev.selectedLabels.includes(label)
        ? prev.selectedLabels.filter((item) => item !== label)
        : [...prev.selectedLabels, label],
      view: prev.view === "merge" ? "all" : prev.view,
    }));
  };

  const clearAllFilters = () => {
    setDebouncedKeyword("");
    updateState((prev) => ({
      ...prev,
      channelFilter: "",
      morningFilter: "",
      archiveReason: "",
      selectedLabels: [],
      keyword: "",
      view: "all",
    }));
  };

  const hasFilters =
    view !== "all" ||
    channelFilter !== "" ||
    morningFilter !== "" ||
    activeArchiveReason !== "" ||
    selectedLabels.length > 0 ||
    debouncedKeyword !== "";

  const viewTitle =
    view === "recorded"
      ? entitiesText.recorded
      : view === "friends"
        ? entitiesText.friends
        : view === "contact"
          ? entitiesText.contacts
          : view === "group"
            ? entitiesText.groups
            : view === "merge"
              ? entitiesText.mergeSuggestions
              : view === "archived"
                ? entitiesText.archived
                : entitiesText.all;

  const activeChannel = channelFilter ? channels?.find((c) => c.id === channelFilter) : undefined;
  const activeMorningName = morningFilter
    ? summaryQuery.data?.channels?.find((ch) => ch.originMorningID === morningFilter)?.originMorningName ||
      channels?.find((c) => c.morningID === morningFilter || c.source?.ownerMorningID === morningFilter)?.morningName ||
      morningFilter
    : "";
  const activeFilterPills: Array<{ key: string; label: string; onRemove: () => void }> = [];
  if (morningFilter) {
    activeFilterPills.push({
      key: `mo:${morningFilter}`,
      label: activeMorningName,
      onRemove: () => updateState((prev) => ({ ...prev, morningFilter: "" })),
    });
  }
  if (channelFilter) {
    activeFilterPills.push({
      key: `ch:${channelFilter}`,
      label: channelLabel(activeChannel, channelFilter),
      onRemove: () => updateState((prev) => ({ ...prev, channelFilter: "" })),
    });
  }
  if (activeArchiveReason) {
    activeFilterPills.push({
      key: `ar:${activeArchiveReason}`,
      label: archiveReasonLabel(activeArchiveReason),
      onRemove: () => updateState((prev) => ({ ...prev, archiveReason: "" })),
    });
  }
  for (const label of selectedLabels) {
    activeFilterPills.push({
      key: `label:${label}`,
      label,
      onRemove: () => toggleLabel(label),
    });
  }

  const launchBatchAnalyze = (targetItems: DirectoryItem[], context: string) => {
    if (targetItems.length === 0) return;
    const prompt = buildBatchAnalyzePrompt(targetItems, context);
    void navigate({ to: "/assistant", search: { prompt } });
  };

  const headerCrumbs =
    view !== "all"
      ? [{ label: entitiesText.peopleGroups, onClick: () => updateState((prev) => ({ ...prev, view: "all" })) }]
      : undefined;
  const headerTitle = view !== "all" ? viewTitle : entitiesText.peopleGroups;

  const resolvedTotal = list.total ?? (list.isPending ? undefined : items.length);
  const headerStatus = (
    <div className="flex items-center gap-2">
      {view === "merge" ? (
        <span className="shrink-0 text-xs text-muted-foreground tabular">
          {formatMessage(entitiesText.pendingMergeCount, {
            count: summaryQuery.data?.counts.pendingMerge ?? 0,
          })}
        </span>
      ) : (
        resolvedTotal !== undefined && (
          <span className="shrink-0 text-xs text-muted-foreground tabular">
            {formatMessage(entitiesText.itemsCount, { count: resolvedTotal })}
          </span>
        )
      )}
    </div>
  );

  const selectedList = items.filter((item) => selectedURIs.has(item.identityURI));
  const peekItem = peekURI ? items.find((item) => item.identityURI === peekURI) : undefined;

  const renderRail = (asDrawer: boolean) => (
    <DirectoryRail
      summary={summaryQuery.data}
      channelList={channels}
      isAdmin={isAdmin}
      view={view}
      channelFilter={channelFilter}
      morningFilter={morningFilter}
      selectedLabels={selectedLabels}
      isDrawer={asDrawer}
      onCloseDrawer={asDrawer ? closeDrawer : undefined}
      onSelectView={(next) => {
        updateState((prev) => ({
          ...prev,
          view: next,
          archiveReason: next === "archived" ? prev.archiveReason : "",
        }));
        setCursorIndex(0);
        setPeekURI(null);
        if (asDrawer) closeDrawer();
      }}
      onSelectChannel={(next) => {
        updateState((prev) => ({ ...prev, channelFilter: next, morningFilter: next ? "" : prev.morningFilter }));
        setCursorIndex(0);
        if (asDrawer) closeDrawer();
      }}
      onSelectMorning={(next) => {
        updateState((prev) => ({ ...prev, morningFilter: next, channelFilter: next ? "" : prev.channelFilter }));
        setCursorIndex(0);
        if (asDrawer) closeDrawer();
      }}
      onToggleLabel={(label) => {
        toggleLabel(label);
        if (asDrawer) closeDrawer();
      }}
      onClearLabels={() => {
        updateState((prev) => ({ ...prev, selectedLabels: [] }));
        if (asDrawer) closeDrawer();
      }}
      onOpenEntity={(uri) => {
        if (asDrawer) closeDrawer();
        onOpenEntity(uri, items.map((entry) => entry.identityURI));
      }}
    />
  );

  return (
    <div className="relative flex min-h-0 flex-1 overflow-hidden">
      {railOpen && !drawerOpen && renderRail(false)}
      {drawerOpen && (
        <>
          <div
            aria-hidden
            data-directory-rail-backdrop=""
            onClick={closeDrawer}
            className="absolute inset-0 z-30 bg-scrim subnav:hidden"
          />
          {renderRail(true)}
        </>
      )}

      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background">
        <PageHeader title={headerTitle} crumbs={headerCrumbs} status={headerStatus} />

        {view === "merge" && isAdmin ? (
          <MergeReviewPanel
            channels={channels}
            onOpenEntity={(uri) => onOpenEntity(uri, [])}
          />
        ) : (
          <>
            <div className="shrink-0 space-y-2 border-b border-border-subtle px-4 py-2.5">
              <div className="flex flex-wrap items-center gap-2">
                <div className="relative min-w-[220px] flex-1">
                  <Search
                    className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
                    aria-hidden
                  />
                  <input
                    ref={searchInputRef}
                    value={keyword}
                    onChange={(e) => {
                      const nextVal = e.target.value;
                      updateState((prev) => ({ ...prev, keyword: nextVal }));
                      setCursorIndex(0);
                    }}
                    aria-label={entitiesText.searchDirectoryPlaceholder}
                    placeholder={entitiesText.searchDirectoryPlaceholder}
                    className="h-8 w-full rounded-control border border-input bg-background pr-10 pl-8 text-xs text-foreground outline-none placeholder:text-faint focus:border-ring"
                  />
                  {keyword ? (
                    <button
                      type="button"
                      onClick={() => {
                        updateState((prev) => ({ ...prev, keyword: "" }));
                        setDebouncedKeyword("");
                      }}
                      aria-label={entitiesText.clearSearch}
                      className="absolute top-1/2 right-2 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:bg-hover hover:text-foreground"
                    >
                      <X className="size-3.5" aria-hidden />
                    </button>
                  ) : (
                    <kbd className="pointer-events-none absolute top-1/2 right-2 -translate-y-1/2 rounded border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground">
                      /
                    </kbd>
                  )}
                </div>

                <select
                  value={sort}
                  onChange={(e) => {
                    const nextSort = e.target.value as DirectorySort;
                    updateState((prev) => ({ ...prev, sort: nextSort }));
                  }}
                  aria-label={entitiesText.sortBy}
                  className="select-chevron h-8 rounded-control border border-input bg-background pr-7 pl-2.5 text-xs text-foreground outline-none focus:border-ring"
                >
                  <option value="activity">{entitiesText.sortActivity}</option>
                  <option value="default">{entitiesText.sortDefault}</option>
                  <option value="refs">{entitiesText.sortRefs}</option>
                  <option value="name">{entitiesText.sortName}</option>
                </select>

                {isAdmin && selectedLabels.length > 0 && items.length > 0 && selectedURIs.size === 0 && (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    data-batch-analyze-filtered=""
                    className="h-8 shrink-0 gap-1.5 text-xs whitespace-nowrap"
                    onClick={() =>
                      launchBatchAnalyze(
                        items,
                        selectedLabels.join(locale === "zh-Hans" ? "、" : ", "),
                      )
                    }
                  >
                    <Sparkles className="size-3.5" aria-hidden />
                    <span>{entitiesText.batchAnalyze}</span>
                  </Button>
                )}
              </div>

              {view === "archived" && (
                <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label={entitiesText.archived} data-archive-reason-filters="">
                  {(
                    [
                      { value: "", label: entitiesText.archiveFilterAll },
                      { value: "channel_removed", label: entitiesText.archiveReasonChannelRemoved },
                      { value: "channel_disabled", label: entitiesText.archiveReasonChannelDisabled },
                      { value: "source_missing", label: entitiesText.archiveReasonSourceMissing },
                    ] as const
                  ).map((option) => {
                    const active = archiveReason === option.value;
                    return (
                      <button
                        key={option.value || "all"}
                        type="button"
                        aria-pressed={active}
                        onClick={() => {
                          updateState((prev) => ({ ...prev, archiveReason: option.value }));
                          setCursorIndex(0);
                        }}
                        className={cn(
                          "inline-flex h-6 items-center rounded-pill px-2.5 text-xs transition-colors",
                          active
                            ? "bg-foreground font-medium text-background"
                            : "border border-border bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                        )}
                      >
                        {option.label}
                      </button>
                    );
                  })}
                </div>
              )}

              {activeFilterPills.length > 0 && (
                <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                  {activeFilterPills.map((pill) => (
                    <span
                      key={pill.key}
                      className="inline-flex items-center gap-1 rounded-pill bg-muted px-2 py-0.5 text-foreground"
                    >
                      <span>{pill.label}</span>
                      <button
                        type="button"
                        onClick={pill.onRemove}
                        aria-label={formatMessage(entitiesText.removeFilter, { label: pill.label })}
                        className="opacity-65 hover:opacity-100"
                      >
                        ×
                      </button>
                    </span>
                  ))}
                  <button
                    type="button"
                    onClick={clearAllFilters}
                    className="px-1 text-muted-foreground hover:text-foreground"
                  >
                    {entitiesText.clearAll}
                  </button>
                </div>
              )}

              {isAdmin && selectedURIs.size > 0 && (
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-border bg-muted/50 px-3 py-1.5 text-xs">
                  <div className="flex items-center gap-2">
                    <span className="font-medium text-foreground tabular">
                      {formatMessage(entitiesText.selectedCount, { count: selectedURIs.size })}
                    </span>
                    <button
                      type="button"
                      onClick={() => setSelectedURIs(new Set())}
                      className="text-muted-foreground hover:text-foreground"
                    >
                      {entitiesText.cancel}
                    </button>
                  </div>
                  <div className="flex items-center gap-2">
                    {showBatchLabel ? (
                      <form
                        onSubmit={(e) => {
                          e.preventDefault();
                          const trimmed = batchLabelDraft.trim();
                          if (trimmed) {
                            batchLabelMutation.mutate({
                              uris: Array.from(selectedURIs),
                              label: trimmed,
                            });
                          }
                        }}
                        className="flex items-center gap-1"
                      >
                        <input
                          value={batchLabelDraft}
                          onChange={(e) => setBatchLabelDraft(e.target.value)}
                          aria-label={entitiesText.batchAddLabelAria}
                          placeholder={entitiesText.batchAddLabelPlaceholder}
                          className="h-6 w-32 rounded border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                          autoFocus
                        />
                        <button
                          type="submit"
                          disabled={batchLabelMutation.isPending}
                          className="h-6 rounded bg-primary px-2 text-[11px] font-medium text-primary-foreground"
                        >
                          {entitiesText.add}
                        </button>
                      </form>
                    ) : (
                      <button
                        type="button"
                        onClick={() => setShowBatchLabel(true)}
                        className="inline-flex h-6 items-center gap-1 rounded-control border border-border bg-card px-2 text-xs hover:bg-hover"
                      >
                        <Tag className="size-3" aria-hidden />
                        <span>{entitiesText.addLabelShort}</span>
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() =>
                        launchBatchAnalyze(
                          selectedList,
                          formatMessage(entitiesText.selectedCount, { count: selectedList.length }),
                        )
                      }
                      className="inline-flex h-6 items-center gap-1 rounded-control bg-primary px-2.5 text-xs font-medium text-primary-foreground hover:opacity-90"
                    >
                      <Sparkles className="size-3" aria-hidden />
                      <span>{entitiesText.batchAnalyze}</span>
                    </button>
                  </div>
                </div>
              )}
            </div>

            <div className="@container/entities-table min-h-0 flex-1 overflow-y-auto pb-16">
              {list.error ? (
                <div className="p-4">
                  <LoadError resource="directory" error={list.error} onRetry={list.retry} />
                </div>
              ) : list.isPending ? (
                <table
                  data-directory-skeleton-table=""
                  className="w-full table-fixed border-collapse text-left text-xs"
                >
                  <thead>
                    <tr>
                      {isAdmin && <Th className="w-9 pr-1 pl-4" />}
                      <Th className={cn(!isAdmin && "pl-4")}>{entitiesText.name}</Th>
                      <Th className="hidden @[600px]/entities-table:table-cell w-[144px] @[800px]/entities-table:w-[172px]">
                        {entitiesText.labels}
                      </Th>
                      <Th className="hidden @[440px]/entities-table:table-cell w-[84px] text-right">
                        {entitiesText.activity}
                      </Th>
                      <Th className="hidden @[500px]/entities-table:table-cell w-[84px] text-right">
                        {entitiesText.relatedContentShort}
                      </Th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-border-subtle">
                    {[0, 1, 2, 3, 4, 5].map((row) => (
                      <tr key={row}>
                        {isAdmin && (
                          <td className="w-9 py-2.5 pr-1 pl-4">
                            <Skeleton className="size-3.5 rounded-sm" />
                          </td>
                        )}
                        <td className={cn("py-2.5 pr-3", !isAdmin && "pl-4")}>
                          <div className="flex items-center gap-2.5">
                            <Skeleton className="size-8 shrink-0 rounded-full" />
                            <div className="min-w-0 flex-1 space-y-1.5">
                              <Skeleton className="h-3.5 w-32" />
                              <Skeleton className="h-3 w-48" />
                            </div>
                          </div>
                        </td>
                        <td className="hidden @[600px]/entities-table:table-cell w-[144px] @[800px]/entities-table:w-[172px] py-2.5 pr-3">
                          <Skeleton className="h-5 w-16 rounded-pill" />
                        </td>
                        <td className="hidden @[440px]/entities-table:table-cell w-[84px] py-2.5 pr-3 text-right">
                          <Skeleton className="ml-auto h-3.5 w-10" />
                        </td>
                        <td className="hidden @[500px]/entities-table:table-cell w-[84px] py-2.5 pr-4 text-right">
                          <Skeleton className="ml-auto h-3.5 w-8" />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              ) : items.length === 0 ? (
                <div className="p-8">
                  {hasFilters ? (
                    <EmptyState
                      icon={<Users />}
                      title={entitiesText.noMatchingEntities}
                      description={entitiesText.noMatchingHint}
                      action={
                        <Button size="sm" variant="outline" onClick={clearAllFilters}>
                          {entitiesText.clearFilters}
                        </Button>
                      }
                    />
                  ) : (
                    <EmptyState
                      icon={<Users />}
                      title={entitiesText.noDirectoryYet}
                      description={entitiesText.noDirectoryDescription}
                    />
                  )}
                </div>
              ) : (
                <>
                  <table className="w-full table-fixed border-collapse text-left text-xs">
                    <thead className="sticky top-0 z-10 border-b border-border bg-background/95 text-[11px] font-medium text-muted-foreground backdrop-blur-xs">
                      <tr>
                        {isAdmin && (
                          <th className="w-9 py-2 pr-1 pl-4 whitespace-nowrap">
                            <input
                              type="checkbox"
                              checked={
                                items.length > 0 &&
                                items.every((item) => selectedURIs.has(item.identityURI))
                              }
                              onChange={() => {
                                if (items.every((item) => selectedURIs.has(item.identityURI))) {
                                  setSelectedURIs(new Set());
                                } else {
                                  setSelectedURIs(new Set(items.map((item) => item.identityURI)));
                                }
                              }}
                              aria-label={entitiesText.selectAll}
                              className="size-3.5 rounded border-input accent-foreground"
                            />
                          </th>
                        )}
                        <th className={cn("py-2 pr-3 whitespace-nowrap", !isAdmin && "pl-4")}>
                          {entitiesText.name}
                        </th>
                        <th className="hidden @[600px]/entities-table:table-cell w-[144px] @[800px]/entities-table:w-[172px] py-2 pr-3 whitespace-nowrap">
                          {entitiesText.labels}
                        </th>
                        <th className="hidden @[440px]/entities-table:table-cell w-[84px] py-2 pr-3 text-right whitespace-nowrap">
                          {entitiesText.activity}
                        </th>
                        <th
                          title={entitiesText.relatedContent}
                          className="hidden @[500px]/entities-table:table-cell w-[84px] py-2 pr-4 text-right whitespace-nowrap"
                        >
                          {entitiesText.relatedContentShort}
                        </th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border-subtle">
                      {items.map((item, idx) => {
                        const isGroup = item.kind === "group";
                        const title = item.name || entitiesText.unknownName;
                        const isCursor = idx === clampedCursor;
                        const isSelected = selectedURIs.has(item.identityURI);
                        const ch = channels?.find((c) => c.id === item.channelID);
                        const chCtx = formatDirectoryChannelContext(item, channels);
                        const labels = item.labels ?? [];
                        const groupSummary = (item.announcement || item.summary || "").trim();
                        const contactNick =
                          item.nickName?.trim() && item.nickName.trim() !== title
                            ? item.nickName.trim()
                            : "";
                        const contactRegion = formatRegion(item);
                        const contactSig = item.signature?.trim() || "";

                        return (
                          <tr
                            key={item.identityURI}
                            data-directory-row=""
                            data-cursor={isCursor ? "true" : undefined}
                            onMouseEnter={() => setCursorIndex(idx)}
                            onClick={() =>
                              onOpenEntity(
                                item.identityURI,
                                items.map((entry) => entry.identityURI),
                              )
                            }
                            className={cn(
                              "group relative cursor-pointer transition-colors",
                              isCursor ? "bg-(--grid-row-hover)" : "hover:bg-(--grid-row-hover)",
                            )}
                          >
                            {isAdmin && (
                              <td
                                className="py-2 pr-1 pl-4 align-middle"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setSelectedURIs((prev) => {
                                    const next = new Set(prev);
                                    if (next.has(item.identityURI)) next.delete(item.identityURI);
                                    else next.add(item.identityURI);
                                    return next;
                                  });
                                }}
                              >
                                <input
                                  type="checkbox"
                                  checked={isSelected}
                                  onChange={() => undefined}
                                  aria-label={formatMessage(entitiesText.selectItem, { name: title })}
                                  className="size-3.5 rounded border-input accent-foreground"
                                />
                              </td>
                            )}

                            <td className={cn("py-2 pr-3 align-middle", !isAdmin && "pl-4")}>
                              <div className="flex min-w-0 items-center gap-2.5">
                                <SourceAvatar
                                  channelID={item.channelID}
                                  contactID={isGroup ? undefined : item.sourceID}
                                  groupID={isGroup ? item.sourceID : undefined}
                                  name={title}
                                  id={item.identityURI}
                                  size={30}
                                  avatarURL={item.avatarURL}
                                  prefetched
                                />
                                <div className="min-w-0 flex-1">
                                  <div className="flex min-w-0 flex-nowrap items-center gap-1.5 overflow-hidden">
                                    <Link
                                      to="/entities"
                                      search={{ uri: item.identityURI, scope: "all", tab: "overview" }}
                                      onClick={(e) => {
                                        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) {
                                          e.stopPropagation();
                                          return;
                                        }
                                        e.preventDefault();
                                        e.stopPropagation();
                                        onOpenEntity(
                                          item.identityURI,
                                          items.map((entry) => entry.identityURI),
                                        );
                                      }}
                                      className="min-w-0 truncate text-[13px] font-medium text-foreground hover:underline"
                                      title={title}
                                    >
                                      {title}
                                    </Link>
                                    {item.pinned && (
                                      <Pin className="size-3 shrink-0 text-faint" aria-hidden />
                                    )}
                                    {isGroup && (
                                      <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                                        {entitiesText.groupIdentity}
                                      </span>
                                    )}
                                    {(item.accountCount ?? 0) >= 2 && (
                                      <span className="shrink-0 rounded-pill bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground tabular">
                                        {formatMessage(entitiesText.accountsCount, {
                                          count: item.accountCount ?? 0,
                                        })}
                                      </span>
                                    )}
                                    {duplicates.has(title) && (
                                      <span className="shrink-0 rounded bg-warning-soft px-1.5 py-0.5 text-[10px] font-medium text-warning">
                                        {entitiesText.duplicateName}
                                      </span>
                                    )}
                                    {item.orphaned && (
                                      <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                                        {archiveReasonLabel(item.archiveReason)}
                                      </span>
                                    )}
                                    {item.isGroupMemberOnly && (
                                      <span className="shrink-0 rounded border border-border px-1.5 py-0.5 text-[10px] text-muted-foreground">
                                        {entitiesText.groupStranger}
                                      </span>
                                    )}
                                    <MatchBadge item={item} />
                                  </div>
                                  <div
                                    data-directory-subline=""
                                    className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[11px] text-muted-foreground"
                                  >
                                    <span className="inline-flex shrink-0 items-center gap-1">
                                      <ChannelIcon
                                        type={ch?.type ?? item.channelType}
                                        icon={ch?.icon}
                                        size={12}
                                        tone="tinted"
                                      />
                                      <span className="max-w-[120px] truncate">
                                        {chCtx.channelName}
                                      </span>
                                    </span>
                                    {chCtx.originName && (
                                      <>
                                        <span className="shrink-0 text-faint" aria-hidden>
                                          ·
                                        </span>
                                        <span className="max-w-[110px] shrink-0 truncate">
                                          {chCtx.originName}
                                        </span>
                                      </>
                                    )}
                                    {!item.orphaned && item.channelOnline === false && (
                                      <>
                                        <span className="shrink-0 text-faint" aria-hidden>
                                          ·
                                        </span>
                                        <span className="shrink-0 text-faint">
                                          {entitiesText.channelOffline}
                                        </span>
                                      </>
                                    )}
                                    {isGroup ? (
                                      <>
                                        {(item.memberCount ?? 0) > 0 && (
                                          <>
                                            <span className="shrink-0 text-faint" aria-hidden>
                                              ·
                                            </span>
                                            <span className="shrink-0 tabular">
                                              {formatMessage(entitiesText.membersCountShort, {
                                                count: item.memberCount ?? 0,
                                              })}
                                            </span>
                                          </>
                                        )}
                                        {groupSummary && (
                                          <>
                                            <span className="shrink-0 text-faint" aria-hidden>
                                              ·
                                            </span>
                                            <span className="min-w-0 truncate">{groupSummary}</span>
                                          </>
                                        )}
                                      </>
                                    ) : (
                                      <>
                                        {contactNick && (
                                          <>
                                            <span className="shrink-0 text-faint" aria-hidden>
                                              ·
                                            </span>
                                            <span className="max-w-[140px] shrink-0 truncate">
                                              {contactNick}
                                            </span>
                                          </>
                                        )}
                                        {contactRegion && (
                                          <>
                                            <span className="shrink-0 text-faint" aria-hidden>
                                              ·
                                            </span>
                                            <span className="shrink-0">{contactRegion}</span>
                                          </>
                                        )}
                                        {contactSig && (
                                          <>
                                            <span className="shrink-0 text-faint" aria-hidden>
                                              ·
                                            </span>
                                            <span className="min-w-0 truncate">{contactSig}</span>
                                          </>
                                        )}
                                      </>
                                    )}
                                  </div>
                                </div>
                              </div>
                            </td>

                            <td className="hidden @[600px]/entities-table:table-cell py-2 pr-3 align-middle">
                              <div className="flex flex-nowrap items-center gap-1 overflow-hidden">
                                {labels.slice(0, 2).map((label) => (
                                  <TagPill key={label} label={label} />
                                ))}
                                {labels.length > 2 && (
                                  <span className="shrink-0 text-[10px] text-faint tabular">
                                    +{labels.length - 2}
                                  </span>
                                )}
                              </div>
                            </td>

                            <td className="hidden @[440px]/entities-table:table-cell py-2 pr-3 text-right align-middle text-[11px] text-muted-foreground whitespace-nowrap tabular">
                              {item.lastActivityAt ? (
                                <Timestamp value={item.lastActivityAt} />
                              ) : (
                                <span className="text-faint">—</span>
                              )}
                            </td>

                            <td className="hidden @[500px]/entities-table:table-cell py-2 pr-4 text-right align-middle font-mono text-[11px] text-foreground tabular">
                              {(item.refCount ?? 0) > 0 ? (
                                item.refCount
                              ) : (
                                <span className="text-faint">—</span>
                              )}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>

                  {list.hasNextPage && (
                    <div className="px-4 py-3">
                      <LoadMore
                        hasNextPage={list.hasNextPage}
                        isFetchingNextPage={list.isFetchingNextPage}
                        fetchNextPage={list.fetchNextPage}
                        count={items.length}
                        total={list.total}
                      />
                    </div>
                  )}
                </>
              )}
            </div>
          </>
        )}
      </div>

      {peekURI && (
        <QuickPeekDrawer
          identityURI={peekURI}
          directoryItem={peekItem}
          channels={channels}
          isAdmin={isAdmin}
          onClose={() => setPeekURI(null)}
          onOpenFull={(uri) => {
            setPeekURI(null);
            onOpenEntity(
              uri,
              items.map((entry) => entry.identityURI),
            );
          }}
        />
      )}
    </div>
  );
}
