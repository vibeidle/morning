import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import {
  Activity,
  AlertCircle,
  AlertTriangle,
  ArrowUp,
  CheckCircle2,
  GitMerge,
  Layers,
  ListTree,
  Radio,
  Rows3,
  Search,
  X,
  Zap,
} from "lucide-react";
import { useCallback, useMemo, useRef, useState } from "react";
import {
  AutomationWorkbenchLayout,
  RailItem,
  RailSection,
} from "@/components/automations/automation-shell";
import { ChannelIcon } from "@/components/channel-icon";
import { EventDrawer } from "@/components/events/event-drawer";
import { EventTypeFilter } from "@/components/events/event-type-filter";
import {
  automationDotsOf,
  EventIcon,
  eventRowAriaLabel,
  formatDayHeading,
  formatHms,
  formatMdHm,
  OutcomeDotMatrix,
  webhookDotsOf,
} from "@/components/events/event-visual";
import { LiveDebugView } from "@/components/events/live-debug-view";
import {
  resolveTimeRangeBounds,
  TimeRangePicker,
  type TimePreset,
  type TimeRangeValue,
} from "@/components/events/time-range-picker";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import {
  client,
  unwrap,
  type Automation,
  type Channel,
  type EventHealth,
  type EventLogPage,
  type EventLogSummary,
  type EventTypeItem,
  type Page as ListPage,
} from "@/lib/api";
import { automationKeys } from "@/lib/automations";
import { channelLabel, useChannels } from "@/lib/channels";
import {
  useDebouncedSearchValue,
  useEventsDrawerKeyboard,
  useEventsHubLive,
  useScrollAnchoredSelection,
} from "@/lib/events-hub";
import { compact, useCursorList } from "@/lib/query";
import { scopeLabels, sessionKey } from "@/lib/scope-labels";
import { cn, formatRelative, parseTime } from "@/lib/utils";
import { eventsText, eventTranslatedName } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

const eventsRoute = getRouteApi("/app/events");

type EventsView = "acted" | "any" | "live";
type StatusFilter = "" | "triggered" | "failed" | "coalesced" | "webhook_error";
const PRESET_SET = new Set<TimePreset>(["all", "15m", "1h", "24h", "today", "7d"]);

function parseTypesParam(raw?: string): string[] {
  if (!raw) return [];
  return [...new Set(raw.split(",").map((s) => s.trim()).filter(Boolean))];
}

function parseTimeRangeFromSearch(search: {
  range?: string;
  from?: string;
  to?: string;
}): TimeRangeValue {
  if (search.from && search.to) {
    return { from: search.from, to: search.to };
  }
  if (search.range && PRESET_SET.has(search.range as TimePreset)) {
    return search.range as TimePreset;
  }
  return "all";
}

function formatChannelLastRelative(lastEventAt?: string, online?: boolean): { text: string; quiet: boolean } {
  if (!online) return { text: eventsText.channelOffline, quiet: false };
  if (!lastEventAt) return { text: "—", quiet: false };
  const dt = parseTime(lastEventAt);
  if (!dt) return { text: "—", quiet: false };
  const diffMs = Date.now() - dt.getTime();
  if (diffMs < 60_000) return { text: eventsText.justNow, quiet: false };
  return { text: formatRelative(lastEventAt), quiet: diffMs > 4 * 3600_000 };
}

export default function EventsPage() {
  useLocale();
  const search = eventsRoute.useSearch();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const view: EventsView = search.view === "any" || search.view === "live" ? search.view : "acted";
  const status: StatusFilter =
    search.outcome === "triggered" ||
    search.outcome === "failed" ||
    search.outcome === "coalesced" ||
    search.outcome === "webhook_error"
      ? search.outcome
      : "";
  const channelID = search.channelID ?? "";
  const selectedTypes = useMemo(() => parseTypesParam(search.type), [search.type]);
  const timeRange = useMemo(() => parseTimeRangeFromSearch(search), [search]);
  const layout: "list" | "session" = search.layout === "session" ? "session" : "list";
  const selectedEventID = search.eventID ?? "";
  const sessionIDFilter = search.sessionID ?? "";
  const messageIDFilter = search.messageID ?? "";
  const automationIDFilter = search.automationID ?? "";
  const q = search.q ?? "";

  const updateSearch = useCallback(
    (patch: Partial<typeof search>) => {
      const merged = { ...search, ...patch };
      void navigate({
        to: "/events",
        search: compact({
          view: merged.view && merged.view !== "acted" ? merged.view : undefined,
          channelID: merged.channelID || undefined,
          type: merged.type || undefined,
          outcome: merged.outcome || undefined,
          sessionID: merged.sessionID || undefined,
          messageID: merged.messageID || undefined,
          automationID: merged.automationID || undefined,
          range: merged.range && merged.range !== "all" ? merged.range : undefined,
          from: merged.from || undefined,
          to: merged.to || undefined,
          eventID: merged.eventID || undefined,
          layout: merged.layout === "session" ? ("session" as const) : undefined,
          q: merged.q || undefined,
        }),
        replace: true,
      });
    },
    [navigate, search],
  );

  const commitSearchQuery = useCallback(
    (next: string) => updateSearch({ q: next || undefined, eventID: undefined }),
    [updateSearch],
  );
  const { draft: qInput, setDraft: setQInput, commitNow: commitQInput } = useDebouncedSearchValue(
    q,
    commitSearchQuery,
    250,
  );

  const channelsQuery = useChannels();
  const channels = useMemo(() => channelsQuery.data ?? [], [channelsQuery.data]);
  const channelsByID = useMemo(
    () => new Map<string, Channel>(channels.map((c) => [c.id, c] as const)),
    [channels],
  );

  const healthQuery = useQuery({
    queryKey: ["events-health"],
    queryFn: () => unwrap<EventHealth>(client.GET("/api/v1/events/health")),
    refetchInterval: 30_000,
    refetchIntervalInBackground: false,
  });

  const typesQuery = useQuery({
    queryKey: ["events-types"],
    queryFn: async () =>
      (await unwrap<{ items: EventTypeItem[] }>(client.GET("/api/v1/events/types"))).items ?? [],
    staleTime: 30_000,
  });
  const knownTypes = useMemo(() => typesQuery.data ?? [], [typesQuery.data]);

  const automationsQuery = useCursorList<Automation>(
    automationKeys.list(),
    (after) =>
      unwrap<ListPage<Automation>>(
        client.GET("/api/v1/automations", { params: { query: compact({ after, limit: 100 }) } }),
      ),
    { enabled: Boolean(automationIDFilter) },
  );
  const activeRuleName = useMemo(() => {
    if (!automationIDFilter) return "";
    const found = automationsQuery.items.find((a) => a.id === automationIDFilter);
    return found?.name || automationIDFilter;
  }, [automationIDFilter, automationsQuery.items]);

  const effectiveOutcome = status || (view === "any" ? "any" : "acted");
  const trimmedQ = q.trim();
  const resolveLiveTimeBounds = useCallback(() => resolveTimeRangeBounds(timeRange), [timeRange]);

  const logQueryKey = useMemo(
    () => [
      "events-log",
      effectiveOutcome,
      channelID,
      selectedTypes.join(","),
      sessionIDFilter,
      messageIDFilter,
      automationIDFilter,
      trimmedQ,
      typeof timeRange === "string" ? timeRange : `${timeRange.from}|${timeRange.to}`,
    ],
    [
      automationIDFilter,
      channelID,
      effectiveOutcome,
      messageIDFilter,
      selectedTypes,
      sessionIDFilter,
      timeRange,
      trimmedQ,
    ],
  );

  const logQuery = useInfiniteQuery({
    queryKey: logQueryKey,
    enabled: view !== "live",
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) => {
      const bounds = resolveTimeRangeBounds(timeRange);
      const query: Record<string, unknown> = {
        outcome: effectiveOutcome,
        limit: 50,
      };
      if (channelID) query.channelID = channelID;
      if (selectedTypes.length > 0) query.type = selectedTypes.join(",");
      if (sessionIDFilter) query.sessionID = sessionIDFilter;
      if (messageIDFilter) query.messageID = messageIDFilter;
      if (automationIDFilter) query.automationID = automationIDFilter;
      if (trimmedQ) query.q = trimmedQ;
      if (bounds.from) query.from = bounds.from;
      if (bounds.to) query.to = bounds.to;
      if (pageParam) query.after = pageParam;
      return unwrap<EventLogPage>(
        client.GET("/api/v1/events/log", { params: { query: query as never } }),
      );
    },
    getNextPageParam: (last) => (last.hasMore && last.nextCursor ? last.nextCursor : undefined),
  });

  const [hoveredRawEventID, setHoveredRawEventID] = useState<string | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);

  const pageEventIDs = useMemo(() => {
    const out: string[] = [];
    for (const page of logQuery.data?.pages ?? []) {
      for (const item of page.items) out.push(item.eventID);
    }
    return out;
  }, [logQuery.data]);

  const queryKeyToken = logQueryKey.join("|");
  const {
    patchedByID,
    freshIDs,
    pendingCount,
    loadNewArrivals,
    onListScroll,
    flushPendingIfCalm,
  } = useEventsHubLive({
    enabled: view !== "live",
    view,
    outcome: effectiveOutcome,
    channelID,
    selectedTypes,
    q: trimmedQ,
    sessionID: sessionIDFilter,
    messageID: messageIDFilter,
    automationID: automationIDFilter,
    resolveTimeBounds: resolveLiveTimeBounds,
    queryKeyToken,
    baseDataUpdatedAt: logQuery.dataUpdatedAt,
    firstPage: logQuery.data?.pages?.[0],
    pageCount: logQuery.data?.pages?.length ?? 0,
    visibleIDs: pageEventIDs,
    selectedEventID,
    scrollRef,
    webhookUnackedDrops: healthQuery.data?.drops?.webhookUnackedDrops,
    refetchLog: () => logQuery.refetch(),
  });

  const items = useMemo(() => {
    const seen = new Set<string>();
    const out: EventLogSummary[] = [];
    for (const page of logQuery.data?.pages ?? []) {
      for (const item of page.items) {
        if (seen.has(item.eventID)) continue;
        seen.add(item.eventID);
        out.push(patchedByID[item.eventID] ?? item);
      }
    }
    return out;
  }, [logQuery.data, patchedByID]);

  const labelsStore = scopeLabels(queryClient);
  const sessionNameOf = useCallback(
    (chID?: string, sessID?: string): string => {
      if (!chID || !sessID) return "";
      const cached = labelsStore.lookup(sessionKey(chID, sessID));
      return typeof cached === "string" && cached.trim() ? cached : sessID;
    },
    [labelsStore],
  );

  const applyEventID = useCallback(
    (nextID: string) => updateSearch({ eventID: nextID || undefined }),
    [updateSearch],
  );

  const selectEvent = useScrollAnchoredSelection(
    scrollRef,
    selectedEventID,
    applyEventID,
    flushPendingIfCalm,
  );

  const selectedIndex = useMemo(
    () => (selectedEventID ? items.findIndex((item) => item.eventID === selectedEventID) : -1),
    [items, selectedEventID],
  );

  const stepSelected = useCallback(
    (delta: -1 | 1) => {
      if (selectedIndex < 0) return;
      const target = items[selectedIndex + delta];
      if (target) updateSearch({ eventID: target.eventID });
    },
    [items, selectedIndex, updateSearch],
  );

  const closeSelected = useCallback(() => selectEvent(""), [selectEvent]);

  useEventsDrawerKeyboard(Boolean(selectedEventID) && view !== "live", closeSelected, stepSelected);

  const dayGroups = useMemo(() => {
    const out: Array<{ label: string; rows: EventLogSummary[] }> = [];
    for (const row of items) {
      const label = formatDayHeading(row.time);
      const last = out[out.length - 1];
      if (!last || last.label !== label) out.push({ label, rows: [row] });
      else last.rows.push(row);
    }
    return out;
  }, [items]);

  const sessionGroups = useMemo(() => {
    const byKey = new Map<
      string,
      { chID: string; sessionID: string; sessionName: string; day: string; rows: EventLogSummary[] }
    >();
    for (const row of items) {
      const day = formatDayHeading(row.time);
      const key = `${row.channelID}:${row.sessionID || ""}:${day}`;
      const existing = byKey.get(key);
      if (existing) {
        if (!existing.sessionName && row.sessionName) existing.sessionName = row.sessionName;
        existing.rows.push(row);
      } else {
        byKey.set(key, {
          chID: row.channelID,
          sessionID: row.sessionID || "",
          sessionName: row.sessionName || "",
          day,
          rows: [row],
        });
      }
    }
    return [...byKey.values()];
  }, [items]);

  const railChannels = useMemo(() => {
    const healthChannels = healthQuery.data?.channels ?? [];
    if (healthChannels.length > 0) return healthChannels;
    return channels.map((c) => ({
      channelID: c.id,
      channelType: c.type,
      name: channelLabel(c),
      online: Boolean(c.online),
      lastEventAt: undefined as string | undefined,
    }));
  }, [channels, healthQuery.data?.channels]);

  const coverageFrom =
    logQuery.data?.pages?.[0]?.coverageFrom ?? healthQuery.data?.coverageFrom;

  const hasActiveFilters = Boolean(
    status ||
      channelID ||
      selectedTypes.length > 0 ||
      sessionIDFilter ||
      messageIDFilter ||
      automationIDFilter ||
      q.trim() ||
      timeRange !== "all",
  );

  const rail = (
    <>
      <RailSection title={eventsText.viewSection}>
        <RailItem
          label={eventsText.viewActed}
          icon={<Zap className="size-[15px]" aria-hidden />}
          active={view === "acted"}
          onClick={() => updateSearch({ view: "acted", outcome: undefined, eventID: undefined })}
        />
        <RailItem
          label={eventsText.viewAny}
          icon={<Layers className="size-[15px]" aria-hidden />}
          active={view === "any"}
          onClick={() => updateSearch({ view: "any", outcome: undefined, eventID: undefined })}
        />
        <RailItem
          label={eventsText.viewLive}
          icon={<Radio className="size-[15px]" aria-hidden />}
          active={view === "live"}
          onClick={() => updateSearch({ view: "live", outcome: undefined, eventID: undefined })}
        />
      </RailSection>

      {view !== "live" && (
        <RailSection title={eventsText.statusSection}>
          <RailItem
            label={eventsText.statusTriggered}
            icon={<CheckCircle2 className="size-[15px] text-success" aria-hidden />}
            active={status === "triggered"}
            onClick={() =>
              updateSearch({ outcome: status === "triggered" ? undefined : "triggered", eventID: undefined })
            }
          />
          <RailItem
            label={eventsText.statusFailed}
            icon={<AlertCircle className="size-[15px] text-destructive" aria-hidden />}
            active={status === "failed"}
            onClick={() =>
              updateSearch({ outcome: status === "failed" ? undefined : "failed", eventID: undefined })
            }
          />
          <RailItem
            label={eventsText.statusCoalesced}
            icon={<GitMerge className="size-[15px] text-muted-foreground" aria-hidden />}
            active={status === "coalesced"}
            onClick={() =>
              updateSearch({ outcome: status === "coalesced" ? undefined : "coalesced", eventID: undefined })
            }
          />
          <RailItem
            label={eventsText.statusWebhookError}
            icon={<AlertTriangle className="size-[15px] text-warning" aria-hidden />}
            active={status === "webhook_error"}
            onClick={() =>
              updateSearch({
                outcome: status === "webhook_error" ? undefined : "webhook_error",
                eventID: undefined,
              })
            }
          />
        </RailSection>
      )}

      {railChannels.length > 0 && (
        <RailSection title={eventsText.channelsSection}>
          {railChannels.map((ch) => {
            const rel = formatChannelLastRelative(ch.lastEventAt, ch.online);
            const active = channelID === ch.channelID;
            const fullChannel = channelsByID.get(ch.channelID);
            const displayName = fullChannel ? channelLabel(fullChannel) : ch.name || ch.channelID;
            return (
              <RailItem
                key={ch.channelID}
                label={displayName}
                active={active}
                title={
                  ch.lastEventAt
                    ? formatMessage(eventsText.lastEventTooltip, { time: formatMdHm(ch.lastEventAt) })
                    : undefined
                }
                icon={
                  <span className="relative inline-flex shrink-0">
                    <ChannelIcon type={ch.channelType} icon={fullChannel?.icon} size={15} tone="tinted" />
                    <span
                      className={cn(
                        "absolute -right-[3px] -bottom-[2px] size-[7px] rounded-full ring-[1.5px] ring-sidebar",
                        !ch.online
                          ? "bg-sidebar shadow-[inset_0_0_0_1.5px_var(--faint)]"
                          : rel.quiet
                            ? "bg-warning"
                            : "bg-success",
                      )}
                    />
                  </span>
                }
                count={rel.text}
                countClassName={cn(
                  "font-sans text-[11px] font-normal",
                  rel.quiet ? "text-warning" : "text-muted-foreground",
                )}
                onClick={() =>
                  updateSearch({
                    channelID: active ? undefined : ch.channelID,
                    eventID: undefined,
                  })
                }
              />
            );
          })}
        </RailSection>
      )}
    </>
  );

  const handlePickEventType = (type: string, rowID: string) => {
    if (selectedEventID) {
      selectEvent(selectedEventID === rowID ? "" : rowID);
      return;
    }
    const onlyThis = selectedTypes.length === 1 && selectedTypes[0] === type;
    updateSearch({ type: onlyThis ? undefined : type, eventID: undefined });
  };

  return (
    <AutomationWorkbenchLayout
      activeView="events"
      mode="list"
      headerTitle={eventsText.title}
      filterSections={rail}
    >
      {view === "live" ? (
        <LiveDebugView
          channelID={channelID || undefined}
          channelsByID={channelsByID}
          knownTypes={knownTypes}
        />
      ) : (
        <div
          data-events-workspace=""
          className="relative flex min-h-0 flex-1 flex-col bg-background"
        >
          <div
            className={cn(
              "@container flex shrink-0 flex-nowrap items-center gap-2 px-6 pt-3.5 pb-2.5",
              selectedEventID && "min-[1240px]:mr-[600px]",
            )}
          >
            <label className="flex h-8 min-w-[110px] flex-1 max-w-[260px] items-center gap-1.5 rounded-control bg-muted px-2.5 text-muted-foreground focus-within:ring-2 focus-within:ring-ring">
              <Search className="size-3.5 shrink-0" aria-hidden />
              <input
                type="search"
                value={qInput}
                onChange={(e) => setQInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    commitQInput();
                  }
                }}
                placeholder={eventsText.searchPlaceholder}
                aria-label={eventsText.searchAria}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                autoComplete="off"
                className="h-full min-w-0 flex-1 border-0 bg-transparent text-[12.5px] text-foreground outline-none placeholder:text-muted-foreground"
              />
            </label>

            <EventTypeFilter
              value={selectedTypes}
              onChange={(next) =>
                updateSearch({ type: next.length > 0 ? next.join(",") : undefined, eventID: undefined })
              }
              knownTypes={knownTypes}
              alignRight={Boolean(selectedEventID)}
            />

            <TimeRangePicker
              value={timeRange}
              coverageFrom={coverageFrom}
              compact={Boolean(selectedEventID)}
              onChange={(next) => {
                if (typeof next === "string") {
                  updateSearch({
                    range: next === "all" ? undefined : next,
                    from: undefined,
                    to: undefined,
                    eventID: undefined,
                  });
                } else {
                  updateSearch({
                    range: undefined,
                    from: next.from,
                    to: next.to,
                    eventID: undefined,
                  });
                }
              }}
            />

            {!selectedEventID && automationIDFilter && (
              <span className="inline-flex h-7 max-w-[200px] items-center gap-1 rounded-chip bg-muted px-2 text-xs text-foreground">
                <span className="truncate">{activeRuleName}</span>
                <button
                  type="button"
                  aria-label={eventsText.clearRuleFilter}
                  onClick={() => updateSearch({ automationID: undefined })}
                  className="inline-flex size-4 shrink-0 items-center justify-center rounded-chip text-muted-foreground hover:bg-active hover:text-foreground"
                >
                  <X className="size-3" aria-hidden />
                </button>
              </span>
            )}

            {!selectedEventID && messageIDFilter && (
              <span className="inline-flex h-7 max-w-[200px] items-center gap-1 rounded-chip bg-muted px-2 font-mono text-xs text-foreground">
                <span className="truncate">{messageIDFilter}</span>
                <button
                  type="button"
                  aria-label={eventsText.clear}
                  onClick={() => updateSearch({ messageID: undefined })}
                  className="inline-flex size-4 shrink-0 items-center justify-center rounded-chip text-muted-foreground hover:bg-active hover:text-foreground"
                >
                  <X className="size-3" aria-hidden />
                </button>
              </span>
            )}

            {!selectedEventID && sessionIDFilter && (
              <span className="inline-flex h-7 max-w-[200px] items-center gap-1 rounded-chip bg-muted px-2 text-xs text-foreground">
                <span className="truncate">{sessionNameOf(channelID, sessionIDFilter)}</span>
                <button
                  type="button"
                  aria-label={eventsText.clear}
                  onClick={() => updateSearch({ sessionID: undefined })}
                  className="inline-flex size-4 shrink-0 items-center justify-center rounded-chip text-muted-foreground hover:bg-active hover:text-foreground"
                >
                  <X className="size-3" aria-hidden />
                </button>
              </span>
            )}

            <span className="flex-1" />

            <div
              role="group"
              aria-label={eventsText.layoutGroupAria}
              className="inline-flex shrink-0 gap-0.5 rounded-[7px] bg-seg-track p-0.5"
            >
              <button
                type="button"
                aria-label={eventsText.layoutList}
                title={eventsText.layoutList}
                aria-pressed={layout === "list"}
                onClick={() => updateSearch({ layout: "list" })}
                className={cn(
                  "inline-flex h-6 items-center justify-center rounded-[5px] px-[7px] text-muted-foreground transition-colors",
                  layout === "list" && "sidebar-active text-foreground",
                )}
              >
                <Rows3 className="size-3.5" aria-hidden />
              </button>
              <button
                type="button"
                aria-label={eventsText.layoutSession}
                title={eventsText.layoutSession}
                aria-pressed={layout === "session"}
                onClick={() => updateSearch({ layout: "session" })}
                className={cn(
                  "inline-flex h-6 items-center justify-center rounded-[5px] px-[7px] text-muted-foreground transition-colors",
                  layout === "session" && "sidebar-active text-foreground",
                )}
              >
                <ListTree className="size-3.5" aria-hidden />
              </button>
            </div>
          </div>

          {pendingCount > 0 && (
            <button
              type="button"
              onClick={() => {
                if (scrollRef.current) scrollRef.current.scrollTop = 0;
                void loadNewArrivals();
              }}
              className={cn(
                "absolute top-[90px] z-12 inline-flex h-[30px] -translate-x-1/2 items-center gap-1.5 rounded-pill bg-primary px-3 text-[12.5px] font-medium text-primary-foreground shadow-popover transition-opacity hover:opacity-90",
                selectedEventID ? "left-[calc((100%-600px)/2)]" : "left-1/2",
              )}
            >
              <ArrowUp className="size-3.5" aria-hidden />
              {formatMessage(eventsText.newEventsPill, { count: pendingCount })}
            </button>
          )}

          <div
            ref={scrollRef}
            onScroll={() => {
              setHoveredRawEventID(null);
              onListScroll();
            }}
            className={cn(
              "min-h-0 flex-1 overflow-y-auto overscroll-contain [overflow-anchor:none]",
              selectedEventID && "min-[1240px]:mr-[600px]",
            )}
          >
            {logQuery.isPending ? (
              <div className="grid gap-2 px-6 py-4">
                <Skeleton className="h-9" />
                <Skeleton className="h-9" />
                <Skeleton className="h-9" />
                <Skeleton className="h-9" />
                <Skeleton className="h-9" />
              </div>
            ) : logQuery.error ? (
              <div className="p-6">
                <LoadError resource="events" error={logQuery.error} onRetry={() => void logQuery.refetch()} />
              </div>
            ) : items.length === 0 ? (
              <div className="flex flex-col items-center gap-3 px-6 py-24 text-[13px] text-muted-foreground">
                <Activity className="size-[22px] text-faint" aria-hidden />
                <span>{eventsText.emptyFiltered}</span>
                {hasActiveFilters && (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() =>
                      updateSearch({
                        outcome: undefined,
                        channelID: undefined,
                        type: undefined,
                        sessionID: undefined,
                        messageID: undefined,
                        automationID: undefined,
                        range: undefined,
                        from: undefined,
                        to: undefined,
                        q: undefined,
                        eventID: undefined,
                      })
                    }
                  >
                    {eventsText.clearFilters}
                  </Button>
                )}
              </div>
            ) : layout === "list" ? (
              <div className="@container pb-6">
                <div
                  data-events-header=""
                  className="sticky top-0 z-5 grid h-8 grid-cols-[minmax(0,1fr)_36px_50px_60px] items-center gap-x-2 border-b border-border-subtle bg-sidebar/95 pr-4 pl-6 text-[11px] font-medium text-muted-foreground backdrop-blur-xs @[720px]:grid-cols-[minmax(170px,220px)_40px_56px_minmax(0,1fr)_72px] @[720px]:gap-x-3 @[720px]:px-6"
                >
                  <span>{eventsText.colEvent}</span>
                  <span>{eventsText.colAutomation}</span>
                  <span>{eventsText.colWebhook}</span>
                  <span className="hidden @[720px]:inline">{eventsText.colSource}</span>
                  <span className="text-right tabular">{eventsText.colTime}</span>
                </div>

                {dayGroups.map((group) => (
                  <section key={group.label}>
                    <div className="px-6 pt-3.5 pb-1.5 text-[11.5px] font-semibold text-sidebar-foreground">
                      {group.label}
                    </div>
                    {group.rows.map((row) => {
                      const selected = selectedEventID === row.eventID;
                      const ch = channelsByID.get(row.channelID);
                      const chName = ch ? channelLabel(ch) : row.channelID;
                      const sourceName =
                        row.sessionName ||
                        (row.sessionID ? sessionNameOf(row.channelID, row.sessionID) : chName);
                      const senderDisplay = row.senderName || row.senderID || "";
                      const who = senderDisplay && senderDisplay !== sourceName ? senderDisplay : "";
                      const translated = eventTranslatedName(row.type);
                      const autoDots = automationDotsOf(row);
                      const hookDots = webhookDotsOf(row);
                      const aria = eventRowAriaLabel(row, sourceName, autoDots, hookDots);

                      return (
                        <div
                          key={row.eventID}
                          data-ev={row.eventID}
                          className={cn(
                            "relative grid h-[52px] grid-cols-[minmax(0,1fr)_36px_50px_60px] items-center gap-x-2 border-b border-border-subtle pr-4 pl-6 text-[13px] transition-colors @[720px]:h-10 @[720px]:grid-cols-[minmax(170px,220px)_40px_56px_minmax(0,1fr)_72px] @[720px]:gap-x-3 @[720px]:px-6",
                            selected ? "bg-selected" : "hover:bg-hover",
                            freshIDs.has(row.eventID) && "event-row-arrive",
                          )}
                        >
                          <button
                            type="button"
                            aria-label={aria}
                            title={sourceName}
                            onClick={() => selectEvent(selected ? "" : row.eventID)}
                            className="absolute inset-0 z-0 h-full w-full cursor-pointer text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring"
                          />

                          <span className="pointer-events-none relative z-1 min-w-0">
                            <span className="flex min-w-0 items-center gap-[7px]">
                              <EventIcon type={row.type} size={16} />
                              <span className="relative flex min-w-0 flex-1 items-center">
                                <button
                                  type="button"
                                  title={translated ? row.type : undefined}
                                  onMouseEnter={() => {
                                    if (translated) setHoveredRawEventID(row.eventID);
                                  }}
                                  onMouseLeave={() => setHoveredRawEventID(null)}
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    handlePickEventType(row.type, row.eventID);
                                  }}
                                  className="pointer-events-auto -ml-1.5 inline-flex max-w-[calc(100%+6px)] min-w-0 items-baseline rounded-[5px] px-1.5 py-0.5 text-left whitespace-nowrap transition-colors hover:bg-active"
                                >
                                  {translated ? (
                                    <span className="min-w-0 truncate font-medium text-foreground">
                                      {translated}
                                    </span>
                                  ) : (
                                    <code className="min-w-0 truncate font-mono text-xs text-foreground">
                                      {row.type}
                                    </code>
                                  )}
                                </button>
                                {hoveredRawEventID === row.eventID && translated && (
                                  <span
                                    role="tooltip"
                                    className="pointer-events-none absolute top-[calc(100%+4px)] left-0 z-50 rounded-card bg-popover px-2 py-1 font-mono text-[11.5px] whitespace-nowrap text-popover-foreground shadow-popover"
                                  >
                                    {row.type}
                                  </span>
                                )}
                              </span>
                            </span>
                            <span className="mt-0.5 block truncate pl-[23px] text-xs text-muted-foreground @[720px]:hidden">
                              {sourceName}
                            </span>
                          </span>

                          <span className="pointer-events-auto relative z-1">
                            <OutcomeDotMatrix
                              dots={autoDots}
                              onClick={() => selectEvent(selected ? "" : row.eventID)}
                            />
                          </span>

                          <span className="pointer-events-auto relative z-1">
                            <OutcomeDotMatrix
                              dots={hookDots}
                              onClick={() => selectEvent(selected ? "" : row.eventID)}
                            />
                          </span>

                          <span className="pointer-events-none relative hidden min-w-0 items-center gap-2 @[720px]:flex">
                            <ChannelIcon type={ch?.type} icon={ch?.icon} size={14} tone="tinted" />
                            <span className="min-w-0 truncate font-medium text-foreground">{sourceName}</span>
                            {who && (
                              <span className="max-w-[112px] shrink-0 truncate text-xs text-muted-foreground">
                                {who}
                              </span>
                            )}
                          </span>

                          <span className="pointer-events-none relative text-right text-xs whitespace-nowrap text-muted-foreground tabular">
                            {formatHms(row.time)}
                          </span>
                        </div>
                      );
                    })}
                  </section>
                ))}

                {logQuery.hasNextPage && (
                  <div className="flex justify-center pt-4">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={logQuery.isFetchingNextPage}
                      onClick={() => void logQuery.fetchNextPage()}
                    >
                      {logQuery.isFetchingNextPage ? shared.loading : shared.loadMore}
                    </Button>
                  </div>
                )}

                {!logQuery.hasNextPage && coverageFrom && (
                  <div
                    data-events-floor=""
                    className="flex items-center gap-3 px-6 pt-5 pb-1 text-[11.5px] text-muted-foreground before:h-px before:flex-1 before:bg-border-subtle after:h-px after:flex-1 after:bg-border-subtle"
                  >
                    {formatMessage(eventsText.retainedSince, { time: formatMdHm(coverageFrom) })}
                  </div>
                )}
              </div>
            ) : (
              <div className="@container pb-6">
                <div className="sticky top-0 z-5 border-b border-border-subtle bg-sidebar/95 px-6 backdrop-blur-xs">
                  <div className="grid h-8 grid-cols-[16px_minmax(0,1fr)_36px_50px_60px] items-center gap-x-2 text-[11px] font-medium text-muted-foreground @[720px]:grid-cols-[16px_minmax(120px,193px)_40px_56px_minmax(0,1fr)_72px] @[720px]:gap-x-3">
                    <span />
                    <span>{eventsText.colEvent}</span>
                    <span>{eventsText.colAutomation}</span>
                    <span>{eventsText.colWebhook}</span>
                    <span className="hidden @[720px]:inline">{eventsText.colSender}</span>
                    <span className="text-right tabular">{eventsText.colTime}</span>
                  </div>
                </div>

                {sessionGroups.map((group) => {
                  const ch = channelsByID.get(group.chID);
                  const chName = ch ? channelLabel(ch) : group.chID;
                  const groupName =
                    group.sessionName ||
                    (group.sessionID ? sessionNameOf(group.chID, group.sessionID) : chName);
                  return (
                    <section key={`${group.chID}:${group.sessionID}:${group.day}`} className="px-6 pt-3.5 pb-1">
                      <div className="flex h-6 items-center gap-2 text-[13px] font-medium text-foreground">
                        <ChannelIcon type={ch?.type} icon={ch?.icon} size={15} tone="tinted" />
                        <span className="min-w-0 truncate" title={groupName}>
                          {groupName}
                        </span>
                        <span className="shrink-0 font-mono text-[11px] font-normal text-muted-foreground tabular">
                          {group.day === eventsText.dayToday ? group.rows.length : group.day}
                        </span>
                      </div>
                      {group.rows.map((row) => {
                        const selected = selectedEventID === row.eventID;
                        const translated = eventTranslatedName(row.type);
                        const autoDots = automationDotsOf(row);
                        const hookDots = webhookDotsOf(row);
                        const senderDisplay = row.senderName || row.senderID || "";
                        const who = senderDisplay && senderDisplay !== groupName ? senderDisplay : "";
                        const aria = eventRowAriaLabel(row, groupName, autoDots, hookDots);

                        return (
                          <div
                            key={row.eventID}
                            data-ev={row.eventID}
                            className={cn(
                              "relative grid h-7 grid-cols-[16px_minmax(0,1fr)_36px_50px_60px] items-center gap-x-2 rounded-control text-[12.5px] transition-colors @[720px]:grid-cols-[16px_minmax(120px,193px)_40px_56px_minmax(0,1fr)_72px] @[720px]:gap-x-3",
                              selected ? "bg-selected" : "hover:bg-hover",
                            )}
                          >
                            <button
                              type="button"
                              aria-label={aria}
                              title={groupName}
                              onClick={() => selectEvent(selected ? "" : row.eventID)}
                              className="absolute inset-0 z-0 h-full w-full cursor-pointer text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring"
                            />
                            <span className="pointer-events-none relative flex items-center justify-center">
                              <EventIcon type={row.type} size={15} />
                            </span>
                            <span className="pointer-events-none relative z-1 flex min-w-0">
                              <button
                                type="button"
                                title={translated ? row.type : undefined}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  handlePickEventType(row.type, row.eventID);
                                }}
                                className="pointer-events-auto -ml-1.5 inline-flex max-w-full min-w-0 items-baseline rounded-[5px] px-1.5 py-0.5 text-left whitespace-nowrap transition-colors hover:bg-active"
                              >
                                {translated ? (
                                  <span className="min-w-0 truncate font-medium text-foreground">
                                    {translated}
                                  </span>
                                ) : (
                                  <code className="min-w-0 truncate font-mono text-xs text-foreground">
                                    {row.type}
                                  </code>
                                )}
                              </button>
                            </span>
                            <span className="pointer-events-auto relative z-1">
                              <OutcomeDotMatrix
                                dots={autoDots}
                                onClick={() => selectEvent(selected ? "" : row.eventID)}
                              />
                            </span>
                            <span className="pointer-events-auto relative z-1">
                              <OutcomeDotMatrix
                                dots={hookDots}
                                onClick={() => selectEvent(selected ? "" : row.eventID)}
                              />
                            </span>
                            <span className="pointer-events-none relative hidden min-w-0 truncate text-muted-foreground @[720px]:block">
                              {who}
                            </span>
                            <span className="pointer-events-none relative text-right text-xs whitespace-nowrap text-muted-foreground tabular">
                              {formatHms(row.time)}
                            </span>
                          </div>
                        );
                      })}
                    </section>
                  );
                })}

                {logQuery.hasNextPage && (
                  <div className="flex justify-center pt-4">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={logQuery.isFetchingNextPage}
                      onClick={() => void logQuery.fetchNextPage()}
                    >
                      {logQuery.isFetchingNextPage ? shared.loading : shared.loadMore}
                    </Button>
                  </div>
                )}

                {!logQuery.hasNextPage && coverageFrom && (
                  <div
                    data-events-floor=""
                    className="flex items-center gap-3 px-6 pt-5 pb-1 text-[11.5px] text-muted-foreground before:h-px before:flex-1 before:bg-border-subtle after:h-px after:flex-1 after:bg-border-subtle"
                  >
                    {formatMessage(eventsText.retainedSince, { time: formatMdHm(coverageFrom) })}
                  </div>
                )}
              </div>
            )}
          </div>

          {selectedEventID && (
            <>
              <div
                aria-hidden="true"
                data-events-drawer-scrim=""
                onClick={() => selectEvent("")}
                className="absolute inset-0 z-15 bg-black/20 transition-opacity min-[1240px]:hidden"
              />
              <EventDrawer
                eventID={selectedEventID}
                channelsByID={channelsByID}
                sessionNameOf={sessionNameOf}
                hasPrev={selectedIndex > 0}
                hasNext={selectedIndex >= 0 && selectedIndex < items.length - 1}
                onStep={stepSelected}
                onClose={() => selectEvent("")}
                onFilterChannel={(nextChannelID) =>
                  updateSearch({ channelID: nextChannelID, eventID: undefined })
                }
              />
            </>
          )}
        </div>
      )}
    </AutomationWorkbenchLayout>
  );
}
