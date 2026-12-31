import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, ChevronDown, Loader2, Plus, Search, Tag, Trash2, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { StringListInput } from "@/components/pickers";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import { Badge, Skeleton } from "@/components/ui/display";
import { Input, NativeSelect, Textarea } from "@/components/ui/form";
import {
  client,
  unwrap,
  type Channel,
  type IdentityLabelsResp,
  type Page,
  type Session,
  type SessionRule,
  type SessionSearchItem,
  type SessionSearchResp,
} from "@/lib/api";
import { channelLabel, channelSourceDeviceName, useChannels, useChannelsTraits, useReadOnlyChannels } from "@/lib/channels";
import { scopeLabels, sessionKey } from "@/lib/scope-labels";
import { cn, formatRelative } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { chatText } from "@/locales/chat";
import { formatMessage } from "@/locales/format-message";
import { outboxText } from "@/locales/outbox";
import { useLocale } from "@/locales/runtime";

const MAX_COLLAPSED_CHIPS = 6;
const SEARCH_DEBOUNCE_MS = 200;

type PickerSessionItem = {
  id: string;
  name: string;
  remark?: string;
  kind?: "group" | "contact";
  lastMessageTime?: string;
  content?: string;
  source?: "online" | "backup" | "directory";
};

function sessionToPickerItem(item: Session, fromBackup: boolean): PickerSessionItem {
  return {
    id: item.id,
    name: item.name?.trim() || item.id,
    kind: item.groupID ? "group" : item.contactID ? "contact" : undefined,
    lastMessageTime: item.lastMessageTime,
    content: item.content,
    source: fromBackup ? "backup" : "online",
  };
}

function searchHitToPickerItem(item: SessionSearchItem): PickerSessionItem {
  return {
    id: item.id,
    name: item.name?.trim() || item.id,
    remark: item.remark,
    kind: item.kind,
    lastMessageTime: item.lastMessageTime,
    content: item.content,
    source: item.source,
  };
}

function PickerCheckBox({ checked }: { checked: boolean }) {
  return (
    <span
      aria-hidden
      className={cn(
        "inline-flex size-4 shrink-0 items-center justify-center rounded-[4px] border transition-colors",
        checked
          ? "border-primary bg-primary text-primary-foreground"
          : "border-input bg-background text-transparent",
      )}
    >
      <Check className="size-3 stroke-[3]" />
    </span>
  );
}

export function SessionPickerDialog({
  channelID,
  channelName,
  selectedIDs,
  onChange,
  disabled,
  triggerLabel,
  onKnownSessions,
}: {
  channelID: string;
  channelName?: string;
  selectedIDs: string[];
  onChange: (ids: string[]) => void;
  disabled?: boolean;
  triggerLabel: string;
  onKnownSessions?: (items: Array<{ id: string; name?: string }>) => void;
}) {
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const [draftSelected, setDraftSelected] = useState<string[]>(selectedIDs);
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [searchLimit, setSearchLimit] = useState(50);
  const searchInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    const trimmed = query.trim();
    if (!trimmed) {
      setDebouncedQuery("");
      setSearchLimit(50);
      return;
    }
    const timer = window.setTimeout(() => {
      setDebouncedQuery(trimmed);
      setSearchLimit(50);
    }, SEARCH_DEBOUNCE_MS);
    return () => window.clearTimeout(timer);
  }, [query]);

  const handleOpenChange = (next: boolean) => {
    if (next) {
      setDraftSelected([...selectedIDs]);
      setQuery("");
      setDebouncedQuery("");
      setSearchLimit(50);
      window.setTimeout(() => searchInputRef.current?.focus(), 20);
    }
    setOpen(next);
  };

  const sessions = useInfiniteQuery({
    queryKey: ["picker-sessions", channelID],
    enabled: open && !!channelID,
    initialPageParam: undefined as string | undefined,
    staleTime: 30_000,
    retry: false,
    queryFn: async ({ pageParam }) => {
      const response = await client.GET("/api/v1/channels/{channelID}/sessions", {
        params: { path: { channelID }, query: { after: pageParam, limit: 50 } },
      });
      const fromBackup = response.response?.headers?.get("X-Morning-Source")?.toLowerCase() === "backup";
      const page = await unwrap<Page<Session>>(Promise.resolve(response));
      scopeLabels(queryClient).onPage((item: Session) => [sessionKey(channelID, item.id), item.name ?? ""])(page.items);
      if (onKnownSessions && page.items.length) onKnownSessions(page.items);
      return { ...page, fromBackup };
    },
    getNextPageParam: (last) => (last.pagination?.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const search = useQuery({
    queryKey: ["picker-sessions-search", channelID, debouncedQuery, searchLimit],
    enabled: open && !!channelID && debouncedQuery.length > 0,
    staleTime: 15_000,
    retry: false,
    queryFn: async () => {
      const res = await unwrap<SessionSearchResp>(
        client.GET("/api/v1/channels/{channelID}/sessions/search", {
          params: { path: { channelID }, query: { q: debouncedQuery, limit: searchLimit } },
        }),
      );
      const items = res.items ?? [];
      scopeLabels(queryClient).onPage((item: SessionSearchItem) => [sessionKey(channelID, item.id), item.name ?? ""])(items);
      if (onKnownSessions && items.length) onKnownSessions(items);
      return res;
    },
  });

  const loadedItems = useMemo<PickerSessionItem[]>(() => {
    const out: PickerSessionItem[] = [];
    const seen = new Set<string>();
    for (const page of sessions.data?.pages ?? []) {
      for (const item of page.items ?? []) {
        if (seen.has(item.id)) continue;
        seen.add(item.id);
        out.push(sessionToPickerItem(item, page.fromBackup));
      }
    }
    return out;
  }, [sessions.data]);

  const queryTrim = query.trim();
  const isSearchMode = queryTrim.length > 0;
  const searchSynced = debouncedQuery === queryTrim;
  const isSearchingServer = isSearchMode && (!searchSynced || search.isFetching);

  const visibleItems = useMemo<PickerSessionItem[]>(() => {
    if (!isSearchMode) return loadedItems;
    const qLower = queryTrim.toLowerCase();
    const clientMatches = loadedItems.filter(
      (item) =>
        item.name.toLowerCase().includes(qLower) ||
        item.id.toLowerCase().includes(qLower) ||
        (item.content?.toLowerCase().includes(qLower) ?? false),
    );
    const serverHits = searchSynced ? (search.data?.items ?? []).map(searchHitToPickerItem) : [];
    const merged: PickerSessionItem[] = [];
    const seen = new Set<string>();
    const clientByID = new Map(clientMatches.map((item) => [item.id, item] as const));

    for (const hit of serverHits) {
      if (seen.has(hit.id)) continue;
      seen.add(hit.id);
      const loaded = clientByID.get(hit.id);
      merged.push({
        ...hit,
        name: hit.name || loaded?.name || hit.id,
        kind: hit.kind ?? loaded?.kind,
        lastMessageTime: hit.lastMessageTime || loaded?.lastMessageTime,
        content: hit.content || loaded?.content,
      });
    }
    for (const item of clientMatches) {
      if (seen.has(item.id)) continue;
      seen.add(item.id);
      merged.push(item);
    }
    return merged;
  }, [isSearchMode, loadedItems, queryTrim, search.data?.items, searchSynced]);

  const draftSet = useMemo(() => new Set(draftSelected), [draftSelected]);
  const visibleIDSet = useMemo(() => new Set(visibleItems.map((item) => item.id)), [visibleItems]);
  const allVisibleSelected = visibleItems.length > 0 && visibleItems.every((item) => draftSet.has(item.id));
  const initialLoading = !isSearchMode && sessions.isPending;

  const canAddManualID = isSearchMode && !isSearchingServer && visibleItems.length === 0;

  const addManualSessionID = () => {
    const id = query.trim();
    if (!id) return;
    setDraftSelected((prev) => (prev.includes(id) ? prev : [...prev, id]));
    setQuery("");
    setDebouncedQuery("");
    setSearchLimit(50);
  };

  const toggleDraft = (sessionID: string) => {
    setDraftSelected((prev) =>
      prev.includes(sessionID) ? prev.filter((id) => id !== sessionID) : [...prev, sessionID],
    );
  };

  const handleToggleVisible = () => {
    if (visibleItems.length === 0) return;
    if (allVisibleSelected) {
      setDraftSelected((prev) => prev.filter((id) => !visibleIDSet.has(id)));
    } else {
      setDraftSelected((prev) => {
        const next = [...prev];
        for (const item of visibleItems) {
          if (!draftSet.has(item.id)) next.push(item.id);
        }
        return next;
      });
    }
  };

  const handleInvertVisible = () => {
    if (visibleItems.length === 0) return;
    setDraftSelected((prev) => {
      const outside = prev.filter((id) => !visibleIDSet.has(id));
      const flipped = visibleItems.map((item) => item.id).filter((id) => !draftSet.has(id));
      return [...outside, ...flipped];
    });
  };

  const hasMoreRecent = !isSearchMode && Boolean(sessions.hasNextPage);
  const hasMoreSearch = isSearchMode && searchSynced && Boolean(search.data?.hasMore) && searchLimit < 100;
  const searchHasMoreBeyondVisible = isSearchMode && searchSynced && Boolean(search.data?.hasMore);
  const searchHitMaxCap = searchHasMoreBeyondVisible && !hasMoreSearch;

  const statusHeading = isSearchingServer
    ? automationsText.searchingDirectoryAndBackup
    : isSearchMode
      ? searchHasMoreBeyondVisible
        ? formatMessage(automationsText.searchResultMoreHeading, { count: visibleItems.length })
        : formatMessage(automationsText.searchResultCountHeading, { count: visibleItems.length })
      : automationsText.recentActiveHeading;

  const footerHint = hasMoreRecent
    ? automationsText.useAllSessionsHint
    : hasMoreSearch
      ? formatMessage(automationsText.bulkAppliesToShownHint, { count: visibleItems.length })
      : searchHitMaxCap
        ? automationsText.searchLimitReachedHint
        : "";

  const totalRecent = sessions.data?.pages[0]?.total;
  const subtitle = channelName
    ? totalRecent !== undefined
      ? `${channelName} · ${totalRecent}`
      : channelName
    : channelID;

  return (
    <>
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={disabled || !channelID}
        onClick={() => handleOpenChange(true)}
        className="justify-between gap-1.5 whitespace-nowrap"
      >
        <span className="truncate">{triggerLabel}</span>
        <ChevronDown className="size-3.5 shrink-0 opacity-60" aria-hidden />
      </Button>

      <Dialog open={open} onOpenChange={handleOpenChange}>
        <DialogContent className="flex max-h-[min(680px,calc(100dvh-2rem))] max-w-[560px] flex-col gap-0 overflow-hidden p-0">
          <div className="grid gap-3 border-b border-border-subtle px-5 pt-4 pb-3">
            <DialogHeader title={automationsText.sessionPickerTitle} description={subtitle} />

            <div className="relative">
              <Search
                aria-hidden
                className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
              />
              <Input
                ref={searchInputRef}
                data-session-search=""
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key !== "Enter" || e.nativeEvent.isComposing) return;
                  e.preventDefault();
                  if (canAddManualID) {
                    addManualSessionID();
                  }
                }}
                placeholder={automationsText.searchSessionsPlaceholder}
                aria-label={automationsText.searchSessionsPlaceholder}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                autoComplete="off"
                className="pl-8 text-sm"
              />
            </div>

            <div
              role="toolbar"
              aria-label={automationsText.bulkSelectionToolbarAria}
              className="-mx-2 -mb-1 flex min-h-7 items-center gap-1"
            >
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={visibleItems.length === 0 || initialLoading}
                onClick={handleToggleVisible}
                className="h-7 px-2 text-xs tabular"
              >
                {allVisibleSelected
                  ? automationsText.deselectVisible
                  : formatMessage(automationsText.selectVisibleCount, { count: visibleItems.length })}
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={visibleItems.length === 0 || initialLoading}
                onClick={handleInvertVisible}
                className="h-7 px-2 text-xs"
              >
                {automationsText.invertSelection}
              </Button>
              <span className="flex-1" />
              <span role="status" className="px-1 text-xs text-muted-foreground tabular">
                {formatMessage(automationsText.selectedCountShort, { count: draftSelected.length })}
              </span>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={draftSelected.length === 0}
                onClick={() => setDraftSelected([])}
                className="h-7 px-2 text-xs"
              >
                {automationsText.clearSelection}
              </Button>
            </div>
          </div>

          <div
            role="status"
            className="flex min-h-8 items-center gap-1.5 px-5 pt-1.5 text-xs text-muted-foreground tabular"
          >
            {isSearchingServer && <Loader2 className="size-3 shrink-0 animate-spin" aria-hidden />}
            <span className="truncate">{statusHeading}</span>
          </div>

          <div className="min-h-0 flex-1 overflow-y-auto px-2.5 pt-1 pb-2">
            {initialLoading ? (
              <div className="grid gap-1.5 p-2">
                <Skeleton className="h-10" />
                <Skeleton className="h-10" />
                <Skeleton className="h-10" />
              </div>
            ) : !isSearchMode && sessions.error ? (
              <p className="px-3 py-8 text-center text-xs text-muted-foreground">
                {automationsText.channelOfflineNoBackup}
              </p>
            ) : visibleItems.length === 0 ? (
              canAddManualID ? (
                <div className="grid justify-items-center gap-3 px-4 py-10 text-center text-[13px] text-muted-foreground">
                  <span>{automationsText.noMatchingSessions}</span>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={addManualSessionID}
                    className="h-8 max-w-full gap-1.5 px-3 text-[13px]"
                  >
                    <Plus className="size-3.5 shrink-0" aria-hidden />
                    <span className="truncate">
                      {formatMessage(automationsText.addBySessionID, { id: queryTrim })}
                    </span>
                    <kbd className="rounded border border-border px-1 text-[11px] font-normal text-muted-foreground">
                      {automationsText.enterKeyHint}
                    </kbd>
                  </Button>
                </div>
              ) : isSearchingServer ? (
                <div className="grid gap-1.5 p-2">
                  <Skeleton className="h-10" />
                  <Skeleton className="h-10" />
                </div>
              ) : (
                <p className="px-3 py-8 text-center text-xs text-muted-foreground">
                  {automationsText.noSessionsLoaded}
                </p>
              )
            ) : (
              <div className="grid gap-0.5">
                {visibleItems.map((item) => {
                  const checked = draftSet.has(item.id);
                  const kindText =
                    item.kind === "group"
                      ? automationsText.sessionKindGroup
                      : item.kind === "contact"
                        ? automationsText.sessionKindDirect
                        : "";
                  const subParts = [
                    kindText,
                    item.remark ? formatMessage(automationsText.sessionRemarkPrefix, { remark: item.remark }) : "",
                    !item.remark && item.content ? item.content : "",
                  ].filter(Boolean);
                  const subLine = subParts.join(" · ");

                  return (
                    <button
                      key={item.id}
                      type="button"
                      role="checkbox"
                      aria-checked={checked}
                      aria-label={item.name}
                      onClick={() => toggleDraft(item.id)}
                      className="flex min-h-11 w-full items-center gap-2.5 rounded-control px-2.5 py-1.5 text-left transition-colors hover:bg-hover"
                    >
                      <PickerCheckBox checked={checked} />
                      <span className="grid min-w-0 flex-1 gap-0.5">
                        <span className="truncate text-[13px] font-medium text-foreground">{item.name}</span>
                        {subLine && (
                          <span className="truncate text-xs text-muted-foreground">{subLine}</span>
                        )}
                      </span>
                      {item.source === "backup" && (
                        <Badge tone="neutral" className="shrink-0 px-1.5 py-0 text-[11px] font-normal">
                          {automationsText.backupSource}
                        </Badge>
                      )}
                      {item.lastMessageTime && (
                        <span className="w-16 shrink-0 text-right text-xs text-muted-foreground tabular whitespace-nowrap">
                          {formatRelative(item.lastMessageTime)}
                        </span>
                      )}
                    </button>
                  );
                })}

                {hasMoreRecent && (
                  <div className="flex justify-center pt-1.5">
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      disabled={sessions.isFetchingNextPage}
                      onClick={() => void sessions.fetchNextPage()}
                      className="h-7 px-3 text-xs tabular"
                    >
                      {totalRecent !== undefined
                        ? formatMessage(automationsText.loadMoreSessionsWithTotal, {
                            shown: visibleItems.length,
                            total: totalRecent,
                          })
                        : formatMessage(automationsText.loadMoreSessions, { count: visibleItems.length })}
                    </Button>
                  </div>
                )}

                {hasMoreSearch && (
                  <div className="flex justify-center pt-1.5">
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      disabled={search.isFetching}
                      onClick={() => setSearchLimit(100)}
                      className="h-7 px-3 text-xs tabular"
                    >
                      {formatMessage(automationsText.loadMoreSessions, { count: visibleItems.length })}
                    </Button>
                  </div>
                )}
              </div>
            )}
          </div>

          <div className="flex items-center gap-2 border-t border-border-subtle px-5 py-3">
            <span className="min-w-0 flex-1 text-xs leading-snug text-muted-foreground">{footerHint}</span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setOpen(false)}
            >
              {automationsText.cancel}
            </Button>
            <Button
              type="button"
              size="sm"
              onClick={() => {
                onChange(draftSelected);
                setOpen(false);
              }}
            >
              {automationsText.done}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  );
}

function SessionChip({
  channelID,
  sessionID,
  knownNames,
  onRemove,
}: {
  channelID: string;
  sessionID: string;
  knownNames: Record<string, string>;
  onRemove: () => void;
}) {
  const labels = scopeLabels(useQueryClient());
  const cached = useSyncExternalStore(labels.subscribe, () => labels.lookup(sessionKey(channelID, sessionID)));
  const resolved = knownNames[`${channelID}:${sessionID}`] || (typeof cached === "string" ? cached : "");
  const unknown = cached === null && !resolved;
  const label = resolved || (unknown ? `${automationsText.removedSession} · ${sessionID.slice(-6)}` : sessionID);
  return (
    <span
      className={cn(
        "inline-flex max-w-[260px] items-center gap-1 rounded-chip border px-2 py-0.5 text-xs whitespace-nowrap",
        unknown ? "border-warning/40 bg-warning-soft text-warning" : "bg-muted/60 text-foreground",
      )}
      title={sessionID}
    >
      <span className={cn("truncate", !resolved && "font-mono")}>{label}</span>
      <button
        type="button"
        aria-label={`${automationsText.remove} ${label}`}
        onClick={onRemove}
        className="rounded p-0.5 text-muted-foreground hover:text-foreground"
      >
        <X className="size-3" />
      </button>
    </span>
  );
}

export function SessionChipList({
  channelID,
  sessionIDs,
  knownNames,
  onRemove,
}: {
  channelID: string;
  sessionIDs: string[];
  knownNames: Record<string, string>;
  onRemove: (id: string) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const canCollapse = sessionIDs.length > MAX_COLLAPSED_CHIPS;
  const shown = expanded || !canCollapse ? sessionIDs : sessionIDs.slice(0, MAX_COLLAPSED_CHIPS);
  const hiddenCount = sessionIDs.length - shown.length;

  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {shown.map((id) => (
        <SessionChip
          key={id}
          channelID={channelID}
          sessionID={id}
          knownNames={knownNames}
          onRemove={() => onRemove(id)}
        />
      ))}
      {hiddenCount > 0 && (
        <button
          type="button"
          onClick={() => setExpanded(true)}
          className="inline-flex h-6 items-center rounded-chip px-2 text-xs font-medium text-foreground hover:bg-hover"
        >
          {formatMessage(automationsText.moreChipsCount, { count: hiddenCount })}
        </button>
      )}
      {canCollapse && expanded && (
        <button
          type="button"
          onClick={() => setExpanded(false)}
          className="inline-flex h-6 items-center rounded-chip px-2 text-xs text-muted-foreground hover:bg-hover hover:text-foreground"
        >
          {automationsText.collapseChips}
        </button>
      )}
    </div>
  );
}

function SessionRuleLabelsEditor({
  labels,
  suggestions,
  onChange,
}: {
  labels: string[];
  suggestions: string[];
  onChange: (next: string[]) => void;
}) {
  const [draft, setDraft] = useState("");
  const existing = useMemo(() => new Set(labels), [labels]);
  const unusedSuggestions = useMemo(
    () => suggestions.filter((item) => !existing.has(item)).slice(0, 8),
    [suggestions, existing],
  );
  const addLabel = (raw: string, preserveRaw = false) => {
    const trimmed = raw.trim();
    if (!trimmed) return;
    const normalized = preserveRaw || suggestions.includes(trimmed) ? trimmed : trimmed.replace(/^#/, "");
    if (!normalized || existing.has(normalized)) return;
    onChange([...labels, normalized]);
    setDraft("");
  };
  return (
    <div className="grid gap-1.5" data-rule-labels="">
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
          <Tag className="size-3" aria-hidden />
          {automationsText.sessionLabels}
        </span>
        {labels.map((label) => (
          <span
            key={label}
            className="inline-flex max-w-full items-center gap-1 rounded-chip border bg-muted/60 px-2 py-0.5 text-xs text-foreground whitespace-nowrap"
          >
            {!label.startsWith("#") && <span aria-hidden className="text-muted-foreground">#</span>}
            <span className="truncate">{label}</span>
            <button
              type="button"
              aria-label={`${automationsText.remove} ${label}`}
              onClick={() => onChange(labels.filter((item) => item !== label))}
              className="rounded p-0.5 text-muted-foreground hover:text-foreground"
            >
              <X className="size-3" />
            </button>
          </span>
        ))}
      </div>
      <div className="flex items-center gap-1.5">
        <Input
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing) return;
            if (e.key === "Enter") {
              e.preventDefault();
              addLabel(draft);
            }
          }}
          placeholder={automationsText.sessionLabelsPlaceholder}
          aria-label={automationsText.sessionLabels}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          autoComplete="off"
          className="h-7 text-xs"
        />
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={!draft.trim()}
          onClick={() => addLabel(draft)}
          className="h-7 shrink-0 px-2 text-xs whitespace-nowrap"
        >
          {automationsText.add}
        </Button>
      </div>
      {unusedSuggestions.length > 0 && (
        <div className="flex flex-wrap items-center gap-1">
          {unusedSuggestions.map((item) => (
            <button
              key={item}
              type="button"
              onClick={() => addLabel(item, true)}
              className="inline-flex h-6 items-center gap-1 rounded-pill border border-dashed border-border bg-card px-2 text-[11px] text-muted-foreground transition-colors hover:border-primary/40 hover:text-foreground"
            >
              <Plus className="size-2.5" aria-hidden />
              <span>{item}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

export function ChannelSessionRulesPicker({
  value,
  onChange,
  triggerSelf = false,
  initialSessionNames,
  emptyMessage,
}: {
  value: SessionRule[];
  onChange: (v: SessionRule[]) => void;
  triggerSelf?: boolean;
  initialSessionNames?: Record<string, string>;
  emptyMessage?: string;
}) {
  useLocale();
  const channels = useChannels();
  const labelsQuery = useQuery({
    queryKey: ["identity-labels"],
    staleTime: 30_000,
    retry: false,
    queryFn: () => unwrap<IdentityLabelsResp>(client.GET("/api/v1/identities/labels")),
  });
  const labelSuggestions = useMemo(
    () => (labelsQuery.data?.items ?? []).map((item) => item.label),
    [labelsQuery.data?.items],
  );
  const options = channels.data ?? [];
  const selectedChannels = useMemo(() => {
    const seen = new Set<string>();
    const out: Channel[] = [];
    for (const rule of value) {
      if (!rule.channelID || seen.has(rule.channelID)) continue;
      const found = options.find((c) => c.id === rule.channelID);
      if (found) {
        seen.add(found.id);
        out.push(found);
      }
    }
    return out;
  }, [options, value]);
  const { traitsByID } = useChannelsTraits(selectedChannels);
  const [knownNames, setKnownNames] = useState<Record<string, string>>({});
  const mergedKnownNames = useMemo(
    () => ({ ...(initialSessionNames ?? {}), ...knownNames }),
    [initialSessionNames, knownNames],
  );

  const update = (i: number, rule: SessionRule) => onChange(value.map((r, j) => (j === i ? rule : r)));

  const rememberSessions = (channelID: string, items: Array<{ id: string; name?: string }>) => {
    setKnownNames((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const item of items) {
        const key = `${channelID}:${item.id}`;
        const label = item.name?.trim();
        if (label && next[key] !== label) {
          next[key] = label;
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  };

  return (
    <div className="grid gap-2.5">
      {value.length === 0 && (
        <p className="text-xs text-muted-foreground">{emptyMessage ?? automationsText.noChatsSelected}</p>
      )}
      {value.map((rule, i) => {
        const selectedChannel = options.find((c) => c.id === rule.channelID);
        const traits = selectedChannel ? traitsByID.get(selectedChannel.id) : undefined;
        const noSessionsTrait = Boolean(selectedChannel?.online && traits?.toolsResolved && !traits.hasSessions);
        const toolsLoading = Boolean(selectedChannel?.online && !traits?.toolsResolved);
        const ids = rule.sessionIDs ?? [];
        const ruleLabels = rule.labels ?? [];
        const scopeLabel = ids.length
          ? formatMessage(automationsText.selectedSessionsScope, { count: ids.length })
          : ruleLabels.length
            ? formatMessage(automationsText.selectedLabelsScope, { count: ruleLabels.length })
            : automationsText.allSessionsScope;
        return (
          <div key={i} className="grid gap-2 rounded-control border bg-card/50 p-2.5">
            <div className="flex flex-wrap items-center gap-2">
              <div className="flex min-w-44 flex-1 items-center gap-2">
                {selectedChannel && <ChannelIcon type={selectedChannel.type} icon={selectedChannel.icon} size={15} tone="tinted" />}
                <NativeSelect
                  aria-label={automationsText.channel}
                  value={rule.channelID}
                  onChange={(e) => update(i, { ...rule, channelID: e.target.value, sessionIDs: [] })}
                  className="min-w-0 flex-1"
                >
                  <option value="">{automationsText.chooseAChannel}</option>
                  {options.map((c) => {
                    const sourceDevice = channelSourceDeviceName(c);
                    return (
                      <option key={c.id} value={c.id}>
                        {sourceDevice ? `${channelLabel(c)} · ${sourceDevice}` : channelLabel(c)}
                      </option>
                    );
                  })}
                  {!!rule.channelID && !options.some((c) => c.id === rule.channelID) && (
                    <option value={rule.channelID} disabled>
                      {channelLabel(selectedChannel) || rule.channelID}{automationsText.unavailable}
                    </option>
                  )}
                </NativeSelect>
              </div>
              {noSessionsTrait ? (
                <span className="inline-flex h-8 items-center rounded-control border border-border-subtle bg-muted/40 px-2.5 text-xs whitespace-nowrap text-muted-foreground">
                  {automationsText.channelNoSessionsBadge}
                </span>
              ) : (
                <SessionPickerDialog
                  channelID={rule.channelID}
                  channelName={selectedChannel ? channelLabel(selectedChannel) : rule.channelID}
                  selectedIDs={ids}
                  disabled={toolsLoading}
                  onChange={(nextIDs) =>
                    update(i, {
                      ...rule,
                      ...(nextIDs.length > 0 ? { sessionIDs: nextIDs } : { sessionIDs: [] }),
                    })
                  }
                  triggerLabel={scopeLabel}
                  onKnownSessions={(items) => rememberSessions(rule.channelID, items)}
                />
              )}
              {triggerSelf && (
                <NativeSelect
                  aria-label={automationsText.ownMessages}
                  value={rule.self || "exclude"}
                  onChange={(e) => update(i, { ...rule, self: e.target.value as SessionRule["self"] })}
                  className="w-auto min-w-32 shrink-0"
                >
                  <option value="exclude">{automationsText.excludeOwnMessages}</option>
                  <option value="include">{automationsText.includeOwnMessages}</option>
                  <option value="only">{automationsText.onlyOwnMessages}</option>
                </NativeSelect>
              )}
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label={automationsText.removeAccount}
                onClick={() => onChange(value.filter((_, j) => j !== i))}
              >
                <Trash2 />
              </Button>
            </div>
            {noSessionsTrait && (
              <p className="text-xs text-muted-foreground">{automationsText.channelNoSessionsHint}</p>
            )}
            {ids.length > 0 && (
              <SessionChipList
                channelID={rule.channelID}
                sessionIDs={ids}
                knownNames={mergedKnownNames}
                onRemove={(id) => update(i, { ...rule, sessionIDs: ids.filter((item) => item !== id) })}
              />
            )}
            {!noSessionsTrait && rule.channelID && (
              <SessionRuleLabelsEditor
                labels={ruleLabels}
                suggestions={labelSuggestions}
                onChange={(nextLabels) =>
                  update(i, { ...rule, labels: nextLabels.length ? nextLabels : undefined })
                }
              />
            )}
            {!noSessionsTrait && (
              <details className="text-xs">
                <summary className="w-fit cursor-pointer text-muted-foreground hover:text-foreground">
                  {automationsText.manualSessionIds}
                </summary>
                <div className="mt-1.5">
                  <StringListInput
                    value={ids}
                    onChange={(nextIDs) => update(i, { ...rule, sessionIDs: Array.from(new Set(nextIDs)) })}
                    placeholder={automationsText.sessionIdsEmptyReadsAll}
                  />
                </div>
              </details>
            )}
          </div>
        );
      })}
      <div>
        <Button type="button" variant="outline" size="sm" onClick={() => onChange([...value, { channelID: "", sessionIDs: [] }])}>
          <Plus /> {automationsText.addAccount}
        </Button>
      </div>
    </div>
  );
}

/**
 * ChannelSessionTargetsPicker selects one or more writable {channelID, sessionID} delivery targets
 * using the shared searchable session picker dialog plus a collapsible raw-ID paste fallback.
 */
export function ChannelSessionTargetsPicker({
  channelID,
  onChannelChange,
  sessionIDs,
  onSessionIDsChange,
}: {
  channelID: string;
  onChannelChange: (channelID: string) => void;
  sessionIDs: string[];
  onSessionIDsChange: (sessionIDs: string[]) => void;
}) {
  const channels = useChannels();
  const list = channels.data ?? [];
  const readOnly = useReadOnlyChannels(list);
  const [knownNames, setKnownNames] = useState<Record<string, string>>({});
  const selectedChannel = list.find((c) => c.id === channelID);
  const isReadOnly = readOnly.has(channelID);

  const rememberSessions = (items: Array<{ id: string; name?: string }>) => {
    setKnownNames((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const item of items) {
        const key = `${channelID}:${item.id}`;
        const label = item.name?.trim();
        if (label && next[key] !== label) {
          next[key] = label;
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  };

  return (
    <div className="grid gap-2.5">
      <div className="flex flex-wrap items-center gap-2">
        <div className="flex min-w-44 flex-1 items-center gap-2">
          {selectedChannel && <ChannelIcon type={selectedChannel.type} icon={selectedChannel.icon} size={15} tone="tinted" />}
          <NativeSelect
            aria-label={outboxText.channel}
            value={channelID}
            onChange={(e) => {
              onChannelChange(e.target.value);
              onSessionIDsChange([]);
            }}
            className="min-w-0 flex-1"
          >
            <option value="">{outboxText.chooseAChannel}</option>
            {list.map((c) => (
              <option key={c.id} value={c.id} disabled={readOnly.has(c.id)}>
                {channelLabel(c)}
                {readOnly.has(c.id) ? ` — ${chatText.sourceReadOnly}` : ""}
                {c.online ? "" : outboxText.offline}
              </option>
            ))}
          </NativeSelect>
        </div>
        <SessionPickerDialog
          channelID={channelID}
          channelName={selectedChannel ? channelLabel(selectedChannel) : channelID}
          selectedIDs={sessionIDs}
          onChange={(ids) => onSessionIDsChange(Array.from(new Set(ids)))}
          disabled={!channelID || isReadOnly}
          triggerLabel={
            sessionIDs.length
              ? formatMessage(automationsText.selectedSessionsScope, { count: sessionIDs.length })
              : automationsText.selectSessions
          }
          onKnownSessions={rememberSessions}
        />
      </div>

      {sessionIDs.length > 0 && (
        <SessionChipList
          channelID={channelID}
          sessionIDs={sessionIDs}
          knownNames={knownNames}
          onRemove={(id) => onSessionIDsChange(sessionIDs.filter((item) => item !== id))}
        />
      )}

      <details className="text-xs">
        <summary className="w-fit cursor-pointer text-muted-foreground hover:text-foreground">
          {automationsText.manualSessionIds}
        </summary>
        <div className="mt-1.5 grid gap-1">
          <p className="text-muted-foreground">{outboxText.fullSessionIdsWithinThe}</p>
          <Textarea
            aria-label={outboxText.sessionIds}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            className="font-mono text-xs"
            rows={3}
            value={sessionIDs.join("\n")}
            onChange={(e) => {
              const parsed = e.target.value
                .split(/\n+/)
                .map((s) => s.trim())
                .filter(Boolean);
              onSessionIDsChange(Array.from(new Set(parsed)));
            }}
          />
        </div>
      </details>
    </div>
  );
}
