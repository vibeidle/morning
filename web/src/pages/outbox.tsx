import { useQuery } from "@tanstack/react-query";
import { getRouteApi, Link, useNavigate } from "@tanstack/react-router";
import { CalendarClock, Plus, Puzzle, RotateCw, Send, Users } from "lucide-react";
import { Fragment, useMemo, useState } from "react";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import {
  OutboxSenderAvatar,
  outboxSenderDisplay,
  outboxTaskName,
} from "@/components/automations/outbox-detail-view";
import { OutboxFilterRail } from "@/components/automations/outbox-rail";
import {
  CollapsibleGroupBar,
  GroupSectionHeader,
  WorkbenchTableToolbar,
  WorkbenchToolbarNewButton,
} from "@/components/automations/workbench-ui";
import { ChannelIcon } from "@/components/channel-icon";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { client, unwrap, type Automation, type OutboxTask, type Page as ListPage } from "@/lib/api";
import { useAttentionLiveRefresh, useDebouncedSearch } from "@/lib/attention";
import { automationKeys } from "@/lib/automations";
import { useSession } from "@/lib/auth";
import { botInitials, useBots } from "@/lib/bots";
import { useChannels, useChannelsLive } from "@/lib/channels";
import { readAllPages } from "@/lib/query";
import {
  markOutboxGroupExpanded,
  OUTBOX_GROUPS,
  OUTBOX_TAB_STATUS_QUERY,
  readOutboxExpandedGroups,
  resolveOutboxGroupForStatus,
  resolveOutboxStatusTab,
  useOutboxWorkbenchGroups,
  writeOutboxExpandedGroups,
  type OutboxGroupID,
  type OutboxStatusTab,
} from "@/lib/outbox";
import { cn, formatRelative } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { outboxText } from "@/locales/outbox";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

const outboxRoute = getRouteApi("/app/outbox");

function outboxGroupLabel(id: OutboxGroupID): string {
  switch (id) {
    case "draft":
      return workbenchText.outboxGroupDraft;
    case "failed":
      return workbenchText.outboxGroupFailed;
    case "active":
      return workbenchText.outboxGroupActive;
    case "done":
      return workbenchText.outboxGroupDone;
    case "canceled":
      return workbenchText.outboxGroupCanceled;
  }
}

function outboxRecipientDisplay(task: OutboxTask): {
  title: string;
  meta: string;
  initial: string;
  channelID?: string;
  channelType?: string;
  isMulti: boolean;
} {
  const targets = task.targets ?? [];
  const total = Math.max(targets.length, task.totalCount ?? 0);
  const first = targets[0];
  if (total > 1) {
    const firstName = first?.sessionName || first?.sessionID;
    return {
      title: firstName
        ? formatMessage(workbenchText.outboxTargetCountMulti, { name: firstName, total })
        : formatMessage(workbenchText.outboxTargetCountOnly, { total }),
      meta: first?.channelName || formatMessage(workbenchText.outboxTargetsCount, { total }),
      initial: String(total),
      channelID: first?.channelID,
      channelType: first?.channelType,
      isMulti: true,
    };
  }
  const session = first?.sessionName || first?.sessionID || shared.sendToSessions(total);
  const ch = first?.channelName || first?.channelID || "";
  return {
    title: session,
    meta: ch,
    initial: botInitials(session),
    channelID: first?.channelID,
    channelType: first?.channelType,
    isMulti: false,
  };
}

function outboxRowChip(task: OutboxTask): { label: string; tone: "warning" | "danger" | "primary" | "neutral" } | null {
  if (task.status === "done") return null;
  switch (task.status) {
    case "draft":
      return { label: workbenchText.outboxStatusPendingConfirm, tone: "warning" };
    case "failed":
      return { label: workbenchText.outboxStatusFailed, tone: "danger" };
    case "partial":
      return { label: formatMessage(workbenchText.outboxStatusPartialFailed, { count: task.failedCount ?? 0 }), tone: "danger" };
    case "scheduled":
      return { label: workbenchText.outboxStatusScheduled, tone: "primary" };
    case "pending":
      return { label: workbenchText.outboxStatusQueued, tone: "warning" };
    case "running":
      return { label: workbenchText.outboxStatusSending, tone: "primary" };
    case "canceled":
      return { label: workbenchText.outboxStatusCanceled, tone: "neutral" };
    default:
      return null;
  }
}

const OUTBOX_GRID_COLS =
  "grid-cols-[36px_minmax(108px,156px)_minmax(0,1fr)_104px] gap-x-3 @[720px]/table:grid-cols-[36px_216px_minmax(0,1fr)_148px_120px] @[720px]/table:gap-x-4";

export default function OutboxPage() {
  useLocale();
  const { isAdmin } = useSession();
  const search = outboxRoute.useSearch();
  const navigate = useNavigate();

  const activeTab = resolveOutboxStatusTab(search.status);
  const botID = search.botID ?? "";
  const authorKind = search.authorKind ?? "";
  const channelID = search.channelID ?? "";
  const requested = search.requested === "send" || search.requested === "draft" ? search.requested : undefined;
  const urlQ = search.q ?? "";

  const [manualExpanded, setManualExpanded] = useState<Record<"done" | "canceled", boolean>>(
    readOutboxExpandedGroups,
  );

  const [searchInput, setSearchInput, debouncedQ, setDebouncedQ] = useDebouncedSearch(urlQ, 180, (nextQ) => {
    void navigate({
      to: "/outbox",
      search: (prev) => ({
        ...prev,
        q: nextQ || undefined,
      }),
      replace: true,
    });
  });

  const channelsQuery = useChannels();
  useChannelsLive();
  const channels = useMemo(() => channelsQuery.data ?? [], [channelsQuery.data]);
  const channelsByID = useMemo(() => new Map(channels.map((c) => [c.id, c] as const)), [channels]);
  const botsQuery = useBots(isAdmin);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const botsByID = useMemo(() => new Map(bots.map((b) => [b.id, b] as const)), [bots]);
  const automationsQuery = useQuery({
    queryKey: automationKeys.flatList(),
    enabled: isAdmin,
    staleTime: 30_000,
    queryFn: () =>
      readAllPages<Automation>((cursor) =>
        unwrap<ListPage<Automation>>(
          client.GET("/api/v1/automations", { params: { query: { after: cursor, limit: 200 } } }),
        ),
      ),
  });
  const automationsByID = useMemo(
    () => new Map((automationsQuery.data ?? []).map((a) => [a.id, a] as const)),
    [automationsQuery.data],
  );

  const filters = useMemo(
    () => ({
      channelID: channelID || undefined,
      botID: botID || undefined,
      authorKind: authorKind || undefined,
      requested,
      q: debouncedQ || undefined,
    }),
    [channelID, botID, authorKind, requested, debouncedQ],
  );

  const workbench = useOutboxWorkbenchGroups(filters, {
    activeTab,
    manualExpanded,
    enabled: isAdmin,
  });

  useAttentionLiveRefresh();

  const visibleGroups = useMemo(
    () => (activeTab === "all" ? OUTBOX_GROUPS : OUTBOX_GROUPS.filter((g) => g.id === activeTab)),
    [activeTab],
  );

  const listSearchPayload = useMemo(
    () => ({
      status: activeTab === "all" ? undefined : OUTBOX_TAB_STATUS_QUERY[activeTab],
      channelID: channelID || undefined,
      botID: botID || undefined,
      authorKind: authorKind || undefined,
      requested,
      q: debouncedQ || undefined,
    }),
    [activeTab, channelID, botID, authorKind, requested, debouncedQ],
  );

  const openDetail = (taskID: string, status?: string) => {
    const group = resolveOutboxGroupForStatus(status);
    if (group === "done" || group === "canceled") {
      markOutboxGroupExpanded(group);
    }
    void navigate({
      to: "/outbox/$outboxID",
      params: { outboxID: taskID },
      search: listSearchPayload,
    });
  };

  const selectTab = (nextTab: OutboxStatusTab) => {
    void navigate({
      to: "/outbox",
      search: (prev) => ({
        ...prev,
        status: nextTab === "all" ? undefined : OUTBOX_TAB_STATUS_QUERY[nextTab],
      }),
      replace: true,
    });
  };

  const selectSender = (next: { botID?: string; authorKind?: string }) => {
    void navigate({
      to: "/outbox",
      search: (prev) => ({
        ...prev,
        botID: next.botID,
        authorKind: next.authorKind,
      }),
      replace: true,
    });
  };

  const selectChannel = (nextChannelID: string) => {
    void navigate({
      to: "/outbox",
      search: (prev) => ({
        ...prev,
        channelID: nextChannelID || undefined,
      }),
      replace: true,
    });
  };

  const toggleCollapsibleGroup = (groupID: "done" | "canceled") => {
    setManualExpanded((prev) => {
      const next = { ...prev, [groupID]: !prev[groupID] };
      writeOutboxExpandedGroups(next);
      return next;
    });
  };

  const anyError = visibleGroups.map((g) => workbench.groups[g.id].error).find(Boolean);
  const allPending = visibleGroups.every((g) => workbench.groups[g.id].isPending);
  const totalInView =
    activeTab === "all" ? workbench.counts.all : workbench.counts[activeTab];
  const hasFilters = Boolean(debouncedQ || botID || authorKind || channelID || requested || activeTab !== "all");

  const renderTaskRow = (task: OutboxTask) => {
    const id = task.id ?? "";
    const recipient = outboxRecipientDisplay(task);
    const matchedBot = task.botID ? botsByID.get(task.botID) : undefined;
    const matchedAutomation = task.automationID ? automationsByID.get(task.automationID) : undefined;
    const sender = outboxSenderDisplay(task, { bot: matchedBot, automation: matchedAutomation });
    const chip = outboxRowChip(task);
    const isDim = task.status === "canceled";
    const isRunningMulti =
      (task.status === "running" || task.status === "pending") && (task.totalCount ?? 0) > 1;
    const progressPct =
      isRunningMulti && (task.totalCount ?? 0) > 0
        ? Math.min(100, Math.round(((task.doneCount ?? 0) / (task.totalCount ?? 1)) * 100))
        : 0;

    return (
      <button
        key={id}
        type="button"
        data-outbox-row={id}
        onClick={() => openDetail(id, task.status)}
        className={cn(
          "grid min-h-[56px] w-full items-center border-b border-border-subtle bg-transparent px-4 py-2 text-left transition-colors hover:bg-hover/65 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring",
          OUTBOX_GRID_COLS,
          isDim && "opacity-65",
        )}
      >
        <span className="relative flex size-8 items-center justify-center">
          <span
            className={cn(
              "flex size-8 items-center justify-center rounded-[9px] text-[13px] font-semibold",
              recipient.isMulti ? "bg-muted text-foreground" : "bg-option-6-bg text-option-6-fg",
            )}
          >
            {recipient.isMulti ? <Users aria-hidden className="size-4" /> : recipient.initial}
          </span>
          {!recipient.isMulti && recipient.channelType && (
            <span className="absolute -right-0.5 -bottom-0.5 flex size-3.5 items-center justify-center rounded-[4px] bg-background p-0.5 shadow-xs">
              <ChannelIcon
                type={recipient.channelType}
                icon={recipient.channelID ? channelsByID.get(recipient.channelID)?.icon : undefined}
                size={10}
                tone="tinted"
              />
            </span>
          )}
        </span>

        <span className="flex min-w-0 flex-col gap-0.5">
          <span className="truncate text-[13px] font-semibold text-foreground">{recipient.title}</span>
          {recipient.meta && (
            <span className="truncate text-xs text-muted-foreground">{recipient.meta}</span>
          )}
        </span>

        <span className="flex min-w-0 flex-col gap-0.5">
          <span className="truncate text-[13px] text-foreground">{outboxTaskName(task)}</span>
          {task.contentPreview && (
            <span data-outbox-preview="" className="truncate text-xs text-muted-foreground">
              {task.contentPreview}
            </span>
          )}
        </span>

        <span className="hidden min-w-0 items-center gap-1.5 @[720px]/table:flex">
          <OutboxSenderAvatar sender={sender} size="sm" />
          <span className="flex min-w-0 flex-col">
            <span className="truncate text-[12.5px] text-foreground">{sender.name}</span>
            {sender.pluginBadge ? (
              <span className="inline-flex items-center gap-1 truncate text-[11px] text-muted-foreground">
                <Puzzle className="size-2.5 shrink-0" aria-hidden />
                <span className="truncate font-mono">{sender.pluginBadge}</span>
                {sender.ruleNote && <span className="truncate">· {sender.ruleNote}</span>}
              </span>
            ) : sender.ruleNote ? (
              <span className="truncate text-[11.5px] text-muted-foreground">{sender.ruleNote}</span>
            ) : sender.modeNote ? (
              <span className="truncate text-[11.5px] text-muted-foreground">{sender.modeNote}</span>
            ) : null}
          </span>
        </span>

        <span className="flex min-w-0 flex-col items-end gap-1">
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground tabular whitespace-nowrap">
            {task.status === "scheduled" && <CalendarClock aria-hidden className="size-3 shrink-0" />}
            <span>{formatRelative(task.scheduledAt || task.updatedAt || task.createdAt)}</span>
          </span>
          {isRunningMulti ? (
            <span className="inline-flex items-center gap-1.5 text-[11px] text-foreground tabular whitespace-nowrap">
              <span className="h-[3px] w-12 overflow-hidden rounded-pill bg-muted">
                <span className="block h-full bg-primary" style={{ width: `${progressPct}%` }} />
              </span>
              <span>
                {task.doneCount ?? 0}/{task.totalCount ?? 0}
              </span>
            </span>
          ) : chip ? (
            <Badge tone={chip.tone} className="h-[18px] px-1.5 text-[11px] whitespace-nowrap">
              {chip.label}
            </Badge>
          ) : null}
        </span>
      </button>
    );
  };

  return (
    <AutomationWorkbenchLayout
      activeView="outbox"
      mode="list"
      headerTitle={workbenchText.navOutbox}
      headerMore={[
        {
          label: outboxText.refresh,
          icon: RotateCw,
          disabled: workbench.isFetching,
          onClick: () => workbench.refetchAll(),
        },
      ]}
      filterSections={
        <OutboxFilterRail
          activeTab={activeTab}
          counts={workbench.counts}
          botID={botID}
          authorKind={authorKind}
          channelID={channelID}
          bots={bots}
          channels={channels}
          onSelectTab={selectTab}
          onSelectSender={selectSender}
          onSelectChannel={selectChannel}
        />
      }
    >
      <section aria-label={workbenchText.navOutbox} className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <WorkbenchTableToolbar
          searchValue={searchInput}
          onSearchChange={setSearchInput}
          onClearSearch={() => {
            setDebouncedQ("");
            void navigate({
              to: "/outbox",
              search: (prev) => ({ ...prev, q: undefined }),
              replace: true,
            });
          }}
          searchPlaceholder={workbenchText.outboxSearchPlaceholder}
          searchAriaLabel={workbenchText.outboxSearchAria}
          summary={formatMessage(workbenchText.outboxSummaryCount, { count: totalInView })}
          action={
            <WorkbenchToolbarNewButton
              label={workbenchText.outboxNewMessage}
              onClick={() => void navigate({ to: "/outbox/new" })}
            />
          }
        />

        <div data-outbox-table-scroll="" className="@container/table min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 pb-6 sm:px-6">
          <div className="min-w-0">
            <div
              role="row"
              className={cn(
                "sticky top-0 z-10 grid h-8 items-center border-b border-border bg-background/95 px-4 backdrop-blur-xs",
                OUTBOX_GRID_COLS,
              )}
            >
              <span role="columnheader" className="text-[11px] font-medium text-muted-foreground whitespace-nowrap" />
              <span role="columnheader" className="text-[11px] font-medium text-muted-foreground whitespace-nowrap">
                {workbenchText.outboxColRecipient}
              </span>
              <span role="columnheader" className="text-[11px] font-medium text-muted-foreground whitespace-nowrap">
                {workbenchText.outboxColContent}
              </span>
              <span
                role="columnheader"
                className="hidden text-[11px] font-medium text-muted-foreground whitespace-nowrap @[720px]/table:block"
              >
                {workbenchText.outboxColSender}
              </span>
              <span
                role="columnheader"
                className="text-right text-[11px] font-medium text-muted-foreground whitespace-nowrap"
              >
                {workbenchText.outboxColStatusTime}
              </span>
            </div>

            {allPending ? (
              <div className="grid gap-2 py-4">
                <Skeleton className="h-14" />
                <Skeleton className="h-14" />
                <Skeleton className="h-14" />
              </div>
            ) : !anyError && totalInView === 0 ? (
              <div className="py-12">
                <EmptyState
                  icon={<Send />}
                  title={hasFilters ? workbenchText.outboxEmptyFiltered : workbenchText.outboxEmptyDefault}
                  description={workbenchText.outboxEmptyDesc}
                  action={
                    !hasFilters ? (
                      <Button asChild size="sm">
                        <Link to="/outbox/new">
                          <Plus className="size-3.5" aria-hidden />
                          {workbenchText.outboxNewMessage}
                        </Link>
                      </Button>
                    ) : undefined
                  }
                />
              </div>
            ) : (
              <div>
                {visibleGroups.map((groupSpec) => {
                  const g = workbench.groups[groupSpec.id];
                  const isCollapsible = groupSpec.collapsible && activeTab === "all";
                  if (g.total === 0 && g.items.length === 0 && !g.isPending && !g.error && activeTab === "all") {
                    return null;
                  }

                  return (
                    <Fragment key={groupSpec.id}>
                      {isCollapsible ? (
                        <CollapsibleGroupBar
                          label={outboxGroupLabel(groupSpec.id)}
                          count={g.total}
                          expanded={g.expanded}
                          testAttr={`outbox-${groupSpec.id}`}
                          onToggle={() => toggleCollapsibleGroup(groupSpec.id as "done" | "canceled")}
                        />
                      ) : (
                        (activeTab === "all" || Boolean(g.error)) && (
                          <GroupSectionHeader label={outboxGroupLabel(groupSpec.id)} count={g.total} />
                        )
                      )}

                      {!g.expanded && g.error && (
                        <div data-outbox-group-error={groupSpec.id} className="px-4 py-2">
                          <LoadError resource="outbox" error={g.error} onRetry={g.retry} />
                        </div>
                      )}

                      {g.expanded && (
                        <div data-outbox-group={groupSpec.id}>
                          {g.error && (
                            <div data-outbox-group-error={groupSpec.id} className="px-4 py-2">
                              <LoadError resource="outbox" error={g.error} onRetry={g.retry} />
                            </div>
                          )}
                          {g.isPending && g.items.length === 0 ? (
                            <div className="grid gap-1.5 py-2">
                              <Skeleton className="h-14" />
                              <Skeleton className="h-14" />
                            </div>
                          ) : (
                            <>
                              {g.items.map(renderTaskRow)}
                              {g.hasNextPage && (
                                <div className="flex justify-center py-2">
                                  <Button
                                    type="button"
                                    size="sm"
                                    variant="ghost"
                                    loading={g.isFetchingNextPage}
                                    onClick={() => void g.fetchNextPage()}
                                  >
                                    {shared.loadMore}
                                  </Button>
                                </div>
                              )}
                            </>
                          )}
                        </div>
                      )}
                    </Fragment>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      </section>
    </AutomationWorkbenchLayout>
  );
}
