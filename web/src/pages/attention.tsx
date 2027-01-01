import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { Inbox, RotateCw } from "lucide-react";
import { Fragment, useMemo } from "react";
import {
  ATTENTION_ALL_GROUP_ORDER,
  AttentionFilterRail,
  itemKindMeta,
  itemReasonSummary,
  itemTargetSummary,
  orderAttentionForView,
  resolveAttentionBucket,
} from "@/components/automations/attention-rail";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import { GroupSectionHeader, WorkbenchTableToolbar } from "@/components/automations/workbench-ui";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { Button } from "@/components/ui/button";
import { EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import {
  useAttention,
  useAttentionLiveRefresh,
  useDebouncedSearch,
  useResolvedAttention,
  type AttentionBucket,
  type AttentionItem,
} from "@/lib/attention";
import { useSession } from "@/lib/auth";
import { useBots } from "@/lib/bots";
import { useChannels, useChannelsLive } from "@/lib/channels";
import { compact } from "@/lib/query";
import { cn, formatRelative } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { outboxText } from "@/locales/outbox";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

const attentionRoute = getRouteApi("/app/attention");

const ATTENTION_GRID_COLS =
  "grid-cols-[30px_minmax(0,1fr)_80px] @[700px]/table:grid-cols-[30px_minmax(0,1fr)_140px_230px_80px]";

function attentionGroupLabel(bucketKey: (typeof ATTENTION_ALL_GROUP_ORDER)[number]): string {
  switch (bucketKey) {
    case "outbox":
      return workbenchText.attentionRailDrafts;
    case "action":
      return workbenchText.attentionRailActions;
    case "question":
      return workbenchText.attentionRailQuestions;
    case "attention":
      return workbenchText.attentionRailAttention;
  }
}

function attentionIconBoxBg(item: AttentionItem): string {
  if (item.bucket === "attention" || item.kind === "action_uncertain" || item.kind === "outbox_attention" || item.kind === "automation_expired_once") {
    return "bg-destructive-soft";
  }
  if (item.bucket === "question" || item.kind === "chat_question") {
    return "bg-option-6-bg";
  }
  if (item.bucket === "action" || item.kind === "pending_action" || item.kind === "chat_approval") {
    return "bg-warning-soft";
  }
  return "bg-muted";
}

export default function AttentionPage() {
  useLocale();
  const { isAdmin } = useSession();
  const search = attentionRoute.useSearch();
  const navigate = useNavigate();

  const bucket = resolveAttentionBucket(search.bucket);
  const botID = search.botID ?? "";
  const urlQ = search.q ?? "";

  const [searchInput, setSearchInput, debouncedQ] = useDebouncedSearch(urlQ, 180, (nextQ) => {
    void navigate({
      to: "/attention",
      search: compact({
        bucket: bucket === "all" ? undefined : bucket,
        botID: botID || undefined,
        q: nextQ || undefined,
      }),
      replace: true,
    });
  });

  useChannels();
  useChannelsLive();
  const botsQuery = useBots(isAdmin);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const botsByID = useMemo(() => new Map(bots.map((b) => [b.id, b] as const)), [bots]);

  const isResolved = bucket === "resolved";
  const pendingQuery = useAttention(isResolved ? "all" : bucket, isAdmin && !isResolved, botID, debouncedQ);
  const resolvedQuery = useResolvedAttention(isAdmin && isResolved, botID, debouncedQ);
  const countsQuery = useAttention("all", isAdmin && isResolved, botID, debouncedQ);

  const counts = (isResolved ? countsQuery.data?.counts : pendingQuery.data?.counts) ?? {
    all: 0,
    outbox: 0,
    action: 0,
    question: 0,
    attention: 0,
  };
  const truncated = Boolean(isResolved ? countsQuery.data?.truncated : pendingQuery.data?.truncated);

  const rawItems: AttentionItem[] = useMemo(() => {
    if (isResolved) {
      return (resolvedQuery.data?.pages ?? []).flatMap((p) => p.items ?? []);
    }
    return pendingQuery.data?.items ?? [];
  }, [isResolved, pendingQuery.data?.items, resolvedQuery.data?.pages]);

  const items = useMemo(() => orderAttentionForView(rawItems, bucket), [rawItems, bucket]);

  const groupedAll = useMemo(() => {
    if (bucket !== "all") return null;
    const byBucket = new Map<string, AttentionItem[]>();
    for (const key of ATTENTION_ALL_GROUP_ORDER) byBucket.set(key, []);
    const other: AttentionItem[] = [];
    for (const item of items) {
      const target = byBucket.get(item.bucket);
      if (target) target.push(item);
      else other.push(item);
    }
    const groups: { key: string; label?: string; items: AttentionItem[] }[] = [];
    for (const key of ATTENTION_ALL_GROUP_ORDER) {
      const list = byBucket.get(key) ?? [];
      if (list.length > 0) {
        groups.push({ key, label: attentionGroupLabel(key), items: list });
      }
    }
    if (other.length > 0) {
      groups.push({ key: "other", items: other });
    }
    return groups;
  }, [bucket, items]);

  const listError = isResolved ? resolvedQuery.error : pendingQuery.error;
  const listPending = isResolved ? resolvedQuery.isPending : pendingQuery.isPending;
  const listFetching = isResolved ? resolvedQuery.isFetching : pendingQuery.isFetching;

  useAttentionLiveRefresh();

  const listSearch = useMemo(
    () =>
      compact({
        bucket: bucket === "all" ? undefined : bucket,
        botID: botID || undefined,
        q: debouncedQ || undefined,
      }),
    [bucket, botID, debouncedQ],
  );

  const openItem = (itemID: string) => {
    void navigate({
      to: "/attention/$itemID",
      params: { itemID },
      search: listSearch,
    });
  };

  const selectBucket = (nextBucket: AttentionBucket) => {
    void navigate({
      to: "/attention",
      search: compact({
        bucket: nextBucket === "all" ? undefined : nextBucket,
        botID: botID || undefined,
        q: debouncedQ || undefined,
      }),
      replace: true,
    });
  };

  const selectBotFilter = (nextBotID: string) => {
    void navigate({
      to: "/attention",
      search: compact({
        bucket: bucket === "all" ? undefined : bucket,
        botID: nextBotID || undefined,
        q: debouncedQ || undefined,
      }),
      replace: true,
    });
  };

  const renderItemRow = (item: AttentionItem) => {
    const meta = itemKindMeta(item);
    const Icon = meta.icon;
    const bot = item.botID ? botsByID.get(item.botID) : undefined;
    const fromLabel = item.botName || bot?.name || item.automationName || workbenchText.attentionFromSystem;
    const subLine = itemTargetSummary(item);
    const reasonText = itemReasonSummary(item);
    const timeText = formatRelative(item.updatedAt || item.createdAt);

    return (
      <div
        key={item.id}
        role="row"
        data-attention-row={item.id}
        className="border-b border-border-subtle transition-colors hover:bg-hover/65"
      >
        <button
          type="button"
          onClick={() => openItem(item.id)}
          className={cn(
            "grid min-h-[56px] w-full items-center gap-x-2 px-4 py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring",
            ATTENTION_GRID_COLS,
          )}
        >
          <span className="flex items-center justify-center">
            <span
              className={cn(
                "inline-flex size-[22px] shrink-0 items-center justify-center rounded-[6px]",
                attentionIconBoxBg(item),
              )}
            >
              <Icon className={cn("size-3.5 shrink-0", meta.iconClass)} aria-hidden />
            </span>
          </span>

          <span className="flex min-w-0 flex-col gap-0.5 pr-2">
            <span className="truncate text-[13px] font-medium text-foreground">{item.title}</span>
            {subLine && (
              <span className="truncate text-[12px] text-muted-foreground">{subLine}</span>
            )}
          </span>

          <span className="hidden min-w-0 items-center gap-1.5 @[700px]/table:flex">
            {bot || item.botName ? (
              <>
                <BotAvatar id={bot?.id || item.botID} avatar={bot?.avatar} name={item.botName || bot?.name} disabled={bot ? !bot.enabled : false} size="xs" />
                <span className="truncate text-[12.5px] text-foreground">{fromLabel}</span>
              </>
            ) : (
              <span className="truncate text-[12.5px] text-muted-foreground">{fromLabel}</span>
            )}
          </span>

          <span className="hidden truncate pr-2 text-[12px] text-muted-foreground @[700px]/table:block" title={reasonText}>
            {reasonText}
          </span>

          <span className="flex min-w-0 flex-col items-end gap-0.5">
            <span className="truncate text-right text-[12px] text-muted-foreground tabular">
              {timeText || "—"}
            </span>
            {isResolved && (
              <span className="inline-flex h-[18px] items-center rounded-pill bg-muted px-1.5 text-[11px] font-medium text-muted-foreground whitespace-nowrap">
                {meta.label}
              </span>
            )}
          </span>
        </button>
      </div>
    );
  };

  return (
    <AutomationWorkbenchLayout
      activeView="attention"
      mode="list"
      headerTitle={workbenchText.navAttention}
      headerMore={[
        {
          label: outboxText.refresh,
          icon: RotateCw,
          disabled: listFetching,
          onClick: () => {
            void pendingQuery.refetch();
            void resolvedQuery.refetch();
          },
        },
      ]}
      filterSections={
        <AttentionFilterRail
          bucket={bucket}
          botID={botID}
          bots={bots}
          counts={counts}
          truncated={truncated}
          onSelectBucket={selectBucket}
          onSelectBot={selectBotFilter}
        />
      }
    >
      <section aria-label={workbenchText.attentionListAria} className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <WorkbenchTableToolbar
          searchValue={searchInput}
          onSearchChange={setSearchInput}
          searchPlaceholder={workbenchText.attentionSearchPlaceholder}
          searchAriaLabel={workbenchText.attentionSearchAria}
          summary={
            isResolved
              ? formatMessage(workbenchText.attentionSummaryResolved, { count: items.length })
              : truncated
                ? workbenchText.attentionSummaryTop500
                : formatMessage(workbenchText.attentionSummaryCount, { count: items.length })
          }
        />

        {truncated && !isResolved && (
          <div
            role="status"
            data-attention-truncated=""
            className="border-b border-warning/30 bg-warning-soft px-4 py-2 text-xs text-warning"
          >
            {workbenchText.attentionTruncatedBanner}
          </div>
        )}

        <div className="@container/table min-h-0 flex-1 overflow-y-auto overscroll-contain">
          <div
            role="row"
            className={cn(
              "sticky top-0 z-10 grid h-8 items-center gap-x-2 border-b border-border-subtle bg-sidebar/95 px-4 text-[11px] font-medium text-muted-foreground backdrop-blur-xs",
              ATTENTION_GRID_COLS,
            )}
          >
            <span aria-hidden />
            <span>{workbenchText.attentionColItem}</span>
            <span className="hidden @[700px]/table:block">{workbenchText.attentionColFrom}</span>
            <span className="hidden @[700px]/table:block">{workbenchText.attentionColReason}</span>
            <span className="text-right">{workbenchText.attentionColTime}</span>
          </div>

          {listError ? (
            <div className="p-6">
              <LoadError
                resource="attention"
                error={listError}
                onRetry={() => (isResolved ? void resolvedQuery.refetch() : void pendingQuery.refetch())}
              />
            </div>
          ) : listPending ? (
            <div className="grid gap-1.5 p-4">
              <Skeleton className="h-14" />
              <Skeleton className="h-14" />
              <Skeleton className="h-14" />
            </div>
          ) : items.length === 0 ? (
            <div className="py-12">
              <EmptyState
                icon={<Inbox />}
                title={
                  debouncedQ || botID
                    ? workbenchText.attentionEmptyFiltered
                    : bucket === "attention"
                      ? workbenchText.attentionEmptyAttention
                      : bucket === "action"
                        ? workbenchText.attentionEmptyAction
                        : bucket === "question"
                          ? workbenchText.attentionEmptyQuestion
                          : bucket === "resolved"
                            ? workbenchText.attentionEmptyResolved
                            : workbenchText.attentionEmptyDefault
                }
                description={workbenchText.attentionEmptyDesc}
              />
            </div>
          ) : (
            <div role="table" aria-label={workbenchText.attentionTableAria} data-attention-table="">
              {groupedAll
                ? groupedAll.map((group) => (
                    <Fragment key={group.key}>
                      {group.label && (
                        <GroupSectionHeader label={group.label} count={group.items.length} />
                      )}
                      {group.items.map(renderItemRow)}
                    </Fragment>
                  ))
                : items.map(renderItemRow)}

              {isResolved && resolvedQuery.hasNextPage && (
                <div className="px-4 py-3 text-center">
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    loading={resolvedQuery.isFetchingNextPage}
                    onClick={() => void resolvedQuery.fetchNextPage()}
                  >
                    {shared.loadMore}
                  </Button>
                </div>
              )}
            </div>
          )}
        </div>
      </section>
    </AutomationWorkbenchLayout>
  );
}
