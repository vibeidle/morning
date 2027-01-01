import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import {
  AlertCircle,
  Ban,
  Bot,
  CheckCircle2,
  Clock,
  FileText,
  History,
  Loader2,
  RotateCw,
  X,
} from "lucide-react";
import { useMemo, useState } from "react";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import { RunsFilterRail } from "@/components/automations/runs-rail";
import {
  CollapsibleGroupBar,
  GroupSectionHeader,
  WorkbenchTableToolbar,
} from "@/components/automations/workbench-ui";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { LoadMore } from "@/components/common";
import { Badge, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import type { Automation, Bot as BotRecord, Principal, Run } from "@/lib/api";
import { useDebouncedSearch } from "@/lib/attention";
import { automationKeys } from "@/lib/automations";
import { useBots } from "@/lib/bots";
import { compact } from "@/lib/query";
import {
  displayRunTitle,
  isActiveStatus,
  originLabel,
  readExpandedRunGroups,
  resolveRunsStatusFilter,
  resolveRunsWorkbenchView,
  RUN_GROUP_STATUS,
  stageLabel,
  useRunEvents,
  useRunsWorkbenchGroups,
  writeExpandedRunGroups,
  type RunGroupID,
  type RunsStatusFilter,
  type RunsWorkbenchView,
} from "@/lib/runs";
import { cn, formatDateTime, formatDuration, formatRelative } from "@/lib/utils";
import { agentSessionText } from "@/locales/agent-session";
import { formatMessage } from "@/locales/format-message";
import { outboxText } from "@/locales/outbox";
import { runsText } from "@/locales/runs";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

const runsRoute = getRouteApi("/app/runs");

const RUNS_GRID_COLS =
  "grid-cols-[30px_minmax(0,1fr)_92px_64px] @[720px]/table:grid-cols-[30px_minmax(0,1fr)_128px_132px_92px_64px_56px]";

function RunStatusIcon({ status }: { status?: string }) {
  if (status === "running" || status === "claimed") {
    return <Loader2 className="size-3.5 animate-spin text-primary" aria-label={runsText.filterActive} />;
  }
  if (status === "queued" || status === "pending" || status === "scheduled") {
    return <Clock className="size-3.5 text-primary" aria-label={runsText.filterActive} />;
  }
  if (status === "failed" || status === "partial" || status === "evicted" || status === "interrupted") {
    return <AlertCircle className="size-3.5 text-destructive" aria-label={runsText.filterFailed} />;
  }
  if (status === "canceled") {
    return <Ban className="size-3.5 text-muted-foreground" aria-label={workbenchText.runsStatusCanceledAria} />;
  }
  return <CheckCircle2 className="size-3.5 text-success" aria-label={runsText.filterSucceeded} />;
}

function RunOutputCell({ run }: { run: Run }) {
  const showReport = Boolean(run.hasPrimaryReport || run.runKind === "analysis");
  const attentionCount = run.producedAttentionCount ?? 0;
  const rows = run.insertedRows ?? 0;

  if (attentionCount > 0) {
    return (
      <Badge
        tone="warning"
        data-run-attention-badge={attentionCount}
        className="px-1.5 py-0 text-[10.5px] tabular whitespace-nowrap"
      >
        {formatMessage(workbenchText.runsPendingAttentionBadge, { count: attentionCount })}
      </Badge>
    );
  }
  if (showReport) {
    return (
      <Badge
        tone="primary"
        data-run-report-badge=""
        className="gap-0.5 px-1.5 py-0 text-[10.5px] whitespace-nowrap"
      >
        <FileText className="size-2.5 shrink-0" aria-hidden />
        <span>{runsText.reportMarker}</span>
      </Badge>
    );
  }
  if (rows > 0) {
    return (
      <span className="text-[11.5px] text-muted-foreground tabular whitespace-nowrap">
        +{rows}
      </span>
    );
  }
  return <span className="text-xs text-faint">—</span>;
}

function RunTableRow({
  run,
  bot,
  isQueued,
  isUnrecorded,
  onOpen,
}: {
  run: Run;
  bot?: BotRecord;
  isQueued: boolean;
  isUnrecorded: boolean;
  onOpen: () => void;
}) {
  const title = displayRunTitle(run);
  const active = isActiveStatus(run.status);
  const progressText =
    active && run.stage
      ? [
          stageLabel(run.stage),
          run.totalSteps > 0
            ? `${run.completedSteps}/${run.totalSteps}`
            : run.completedSteps > 0
              ? `${run.completedSteps}`
              : "",
        ]
          .filter(Boolean)
          .join(" · ")
      : "";
  const subParts = [
    isQueued ? workbenchText.runsSubQueued : "",
    isUnrecorded ? workbenchText.runsSubUnrecorded : "",
    progressText,
    run.error?.trim() || "",
    !run.error && run.summary?.trim() ? run.summary.trim() : "",
    !run.error && !run.summary && (run.insertedRows ?? 0) > 0 ? shared.insertedRows(run.insertedRows ?? 0) : "",
  ].filter(Boolean);
  const subLine = subParts.join(" · ");

  const botName = run.botName?.trim();
  const ownerLabel =
    botName || (run.originKind === "chat" ? runsText.assistant : run.automationID ? workbenchText.rulesStandalone : runsText.sourceDirect);
  const triggerText = originLabel(run.originKind) || "—";
  const startedText = formatRelative(run.startedAt);
  const durationText = formatDuration(run.startedAt, run.finishedAt, active);

  return (
    <div
      role="row"
      data-id={run.id}
      data-run-row={run.id}
      data-run-queued={isQueued ? "true" : undefined}
      data-run-unrecorded={isUnrecorded ? "true" : undefined}
      className="border-b border-border-subtle transition-colors hover:bg-hover/65"
    >
      <button
        type="button"
        onClick={onOpen}
        className={cn(
          "grid min-h-[56px] w-full items-center gap-x-2 px-4 py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring",
          RUNS_GRID_COLS,
        )}
      >
        <span className="flex items-center justify-center">
          <RunStatusIcon status={run.status} />
        </span>

        <span className="flex min-w-0 flex-col gap-0.5 pr-2">
          <span className="flex min-w-0 items-center gap-1.5">
            <span className="truncate text-[13px] font-medium text-foreground">{title}</span>
            {run.hasPrimaryReport && (run.producedAttentionCount ?? 0) > 0 && (
              <Badge tone="primary" data-run-report-badge="" className="px-1.5 py-0 text-[10px] whitespace-nowrap">
                {runsText.reportMarker}
              </Badge>
            )}
          </span>
          {subLine && (
            <span
              className={cn(
                "truncate text-[12px]",
                run.error ? "text-destructive" : "text-muted-foreground",
              )}
              title={run.error || run.summary || formatDateTime(run.startedAt, true)}
            >
              {subLine}
            </span>
          )}
        </span>

        <span className="hidden min-w-0 items-center gap-1.5 @[720px]/table:flex">
          {botName ? (
            <>
              <BotAvatar id={bot?.id || run.botID} avatar={bot?.avatar} name={botName} disabled={bot ? !bot.enabled : false} size="xs" />
              <span data-run-bot-badge={run.botID || undefined} className="truncate text-[12.5px] text-foreground">
                {botName}
              </span>
            </>
          ) : (
            <span className="truncate text-[12.5px] text-muted-foreground">{ownerLabel}</span>
          )}
        </span>

        <span className="hidden truncate text-[12px] text-muted-foreground @[720px]/table:block">{triggerText}</span>

        <span
          className="truncate text-[12px] text-muted-foreground tabular"
          title={formatDateTime(run.startedAt, true)}
        >
          {startedText || "—"}
        </span>

        <span className="truncate text-right text-[12px] text-muted-foreground tabular">
          {durationText || "—"}
        </span>

        <span className="hidden items-center justify-end @[720px]/table:flex">
          <RunOutputCell run={run} />
        </span>
      </button>
    </div>
  );
}

export default function RunsPage() {
  useLocale();
  const { data: me } = useQuery<Principal | null>({
    queryKey: ["me"],
    queryFn: async () => null,
    enabled: false,
  });
  const isAdmin = Boolean(me?.admin);
  const queryClient = useQueryClient();
  const search = runsRoute.useSearch();
  const navigate = useNavigate();

  useRunEvents();

  const botsQuery = useBots(isAdmin);
  const bots = botsQuery.data ?? [];
  const botsByID = useMemo(() => new Map(bots.map((item) => [item.id, item])), [bots]);

  const view: RunsWorkbenchView = resolveRunsWorkbenchView(search.view);
  const botID = search.botID ?? "";
  const automationID = search.automationID ?? "";
  const originKind = search.originKind ?? "";
  const statusFilter: RunsStatusFilter = resolveRunsStatusFilter(search.status);
  const source: "automation" | "chat" | "direct" | undefined =
    search.source === "automation" || search.source === "chat" || search.source === "direct"
      ? search.source
      : undefined;

  const [expandedManual, setExpandedManual] = useState<Record<RunGroupID, boolean>>(() => readExpandedRunGroups());
  const doneHideQuiet = search.hideQuiet !== false;

  const setParams = (next: {
    view?: RunsWorkbenchView;
    botID?: string;
    q?: string;
    hideQuiet?: boolean;
    automationID?: string;
    originKind?: string;
    status?: string;
    source?: string;
  }) =>
    void navigate({
      to: "/runs",
      search: compact({
        view: next.view === "all" ? undefined : next.view,
        botID: next.botID || undefined,
        q: next.q || undefined,
        hideQuiet: next.hideQuiet === false ? false : undefined,
        automationID: next.automationID || undefined,
        originKind: next.originKind || undefined,
        status: next.status || undefined,
        source: next.source || undefined,
      }),
      replace: true,
    });

  const [keyword, setKeyword, debouncedQ] = useDebouncedSearch(search.q ?? "", 200, (nextQ) => {
    setParams({
      view,
      botID,
      q: nextQ || undefined,
      hideQuiet: doneHideQuiet ? undefined : false,
      automationID,
      originKind,
      status: statusFilter === "all" ? undefined : RUN_GROUP_STATUS[statusFilter],
      source,
    });
  });

  const filters = useMemo(
    () => ({
      view: view === "all" ? undefined : view,
      botID: botID || undefined,
      q: debouncedQ || undefined,
      automationID: automationID || undefined,
      originKind: originKind || undefined,
      source,
    }),
    [view, botID, debouncedQ, automationID, originKind, source],
  );

  const doneAutoExpanded = statusFilter === "done" || view === "reports" || Boolean(debouncedQ.trim());
  const doneExpanded = doneAutoExpanded || expandedManual.done;

  const { groups, counts, isInitialPending } = useRunsWorkbenchGroups(filters, {
    doneExpanded,
    doneHideQuiet,
  });

  const toggleDoneExpanded = () => {
    const next = { ...expandedManual, done: !doneExpanded };
    setExpandedManual(next);
    writeExpandedRunGroups(next);
  };

  const visibleGroups: RunGroupID[] =
    statusFilter === "all" ? ["active", "failed", "done"] : [statusFilter];

  const listSearch = useMemo(
    () =>
      compact({
        view: view === "all" ? undefined : view,
        botID: botID || undefined,
        q: debouncedQ || undefined,
        hideQuiet: doneHideQuiet ? undefined : false,
        automationID: automationID || undefined,
        originKind: originKind || undefined,
        status: statusFilter === "all" ? undefined : RUN_GROUP_STATUS[statusFilter],
        source,
      }),
    [view, botID, debouncedQ, doneHideQuiet, automationID, originKind, statusFilter, source],
  );

  const openRun = (runID: string) => {
    void navigate({
      to: "/runs/$runID",
      params: { runID },
      search: listSearch,
    });
  };

  const cachedAutomation = automationID
    ? queryClient.getQueryData<Automation>(automationKeys.detail(automationID))
    : undefined;
  const automationLabel = cachedAutomation?.name?.trim()
    ? formatMessage(runsText.automationChip, { name: cachedAutomation.name.trim() })
    : runsText.selectedRule;

  const hasAnyError = visibleGroups.some((g) => Boolean(groups[g].error));
  const totalVisibleCount = visibleGroups.reduce((sum, g) => sum + groups[g].total, 0);
  const isFetching = visibleGroups.some((g) => groups[g].isFetching);

  const selectStatus = (next: RunsStatusFilter) => {
    setParams({
      view,
      botID,
      q: debouncedQ || undefined,
      hideQuiet: doneHideQuiet ? undefined : false,
      automationID,
      originKind,
      status: next === "all" ? undefined : RUN_GROUP_STATUS[next],
      source,
    });
  };

  const selectView = (nextView: RunsWorkbenchView) => {
    setParams({
      view: nextView,
      botID,
      q: debouncedQ || undefined,
      hideQuiet: doneHideQuiet ? undefined : false,
      automationID,
      originKind,
      status: nextView === "reports" ? undefined : statusFilter === "all" ? undefined : RUN_GROUP_STATUS[statusFilter],
      source,
    });
  };

  const selectBot = (nextBotID: string) => {
    setParams({
      view,
      botID: nextBotID,
      q: debouncedQ || undefined,
      hideQuiet: doneHideQuiet ? undefined : false,
      automationID,
      originKind,
      status: statusFilter === "all" ? undefined : RUN_GROUP_STATUS[statusFilter],
      source,
    });
  };

  return (
    <AutomationWorkbenchLayout
      activeView="runs"
      mode="list"
      headerTitle={runsText.runs}
      headerMore={[
        {
          label: agentSessionText.agentRecords,
          icon: Bot,
          link: { to: "/agent-sessions" },
        },
        {
          label: outboxText.refresh,
          icon: RotateCw,
          disabled: isFetching,
          onClick: () => {
            void groups.active.refetch();
            void groups.failed.refetch();
            void groups.done.refetch();
          },
        },
      ]}
      filterSections={
        <RunsFilterRail
          statusFilter={statusFilter}
          view={view}
          botID={botID}
          bots={bots}
          counts={counts}
          onSelectStatus={selectStatus}
          onSelectView={selectView}
          onSelectBot={selectBot}
        />
      }
    >
      <section aria-label={runsText.runs} className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <WorkbenchTableToolbar
          searchValue={keyword}
          onSearchChange={setKeyword}
          searchPlaceholder={workbenchText.runsSearchPlaceholder}
          searchAriaLabel={runsText.searchRunsAria}
          extra={
            automationID ? (
              <span className="inline-flex items-center gap-1 rounded-chip border border-border-subtle bg-sidebar px-2 py-0.5 text-xs text-foreground">
                <span>{automationLabel}</span>
                <button
                  type="button"
                  aria-label={workbenchText.runsClearRuleFilter}
                  onClick={() =>
                    setParams({
                      view,
                      botID,
                      q: debouncedQ || undefined,
                      hideQuiet: doneHideQuiet ? undefined : false,
                      originKind,
                      status: statusFilter === "all" ? undefined : RUN_GROUP_STATUS[statusFilter],
                      source,
                    })
                  }
                  className="rounded p-0.5 text-muted-foreground hover:text-foreground"
                >
                  <X className="size-3" />
                </button>
              </span>
            ) : undefined
          }
        />

        <div className="@container/table min-h-0 flex-1 overflow-y-auto overscroll-contain">
          <div
            role="row"
            className={cn(
              "sticky top-0 z-10 grid h-8 items-center gap-x-2 border-b border-border-subtle bg-sidebar/95 px-4 text-[11px] font-medium text-muted-foreground backdrop-blur-xs",
              RUNS_GRID_COLS,
            )}
          >
            <span aria-hidden />
            <span>{workbenchText.runsColRule}</span>
            <span className="hidden @[720px]/table:block">{workbenchText.runsColOwner}</span>
            <span className="hidden @[720px]/table:block">{workbenchText.runsColTrigger}</span>
            <span>{workbenchText.runsColStarted}</span>
            <span className="text-right">{workbenchText.runsColDuration}</span>
            <span className="hidden text-right @[720px]/table:block">{workbenchText.runsColOutput}</span>
          </div>

          {isInitialPending ? (
            <div className="grid gap-2 p-4">
              <Skeleton className="h-14" />
              <Skeleton className="h-14" />
              <Skeleton className="h-14" />
            </div>
          ) : !hasAnyError && totalVisibleCount === 0 && !visibleGroups.some((g) => groups[g].isPending) ? (
            <div className="py-12">
              <EmptyState
                icon={<History />}
                title={runsText.noRunsYet}
                description={
                  botID || view !== "all" || debouncedQ || statusFilter !== "all" || automationID
                    ? runsText.noMatchingRuns
                    : runsText.runsAppearHereAfterATaskStarts
                }
              />
            </div>
          ) : (
            <div role="table" aria-label={runsText.runs}>
              {visibleGroups.includes("active") &&
                (groups.active.total > 0 || Boolean(groups.active.error) || statusFilter === "active") && (
                  <section data-runs-group="active" aria-label={workbenchText.runsGroupActive}>
                    <GroupSectionHeader label={workbenchText.runsGroupActive} count={groups.active.total} />
                    {groups.active.error && (
                      <div className="px-4 py-2">
                        <LoadError resource="runs" error={groups.active.error} onRetry={groups.active.retry} />
                      </div>
                    )}
                    {groups.active.items.map((run) => (
                      <RunTableRow
                        key={run.id}
                        run={run}
                        bot={run.botID ? botsByID.get(run.botID) : undefined}
                        isQueued={groups.active.queuedIDs.has(run.id)}
                        isUnrecorded={false}
                        onOpen={() => openRun(run.id)}
                      />
                    ))}
                    {groups.active.hasNextPage && (
                      <div className="border-b border-border-subtle px-4 py-2">
                        <LoadMore
                          hasNextPage={groups.active.hasNextPage}
                          isFetchingNextPage={groups.active.isFetchingNextPage}
                          fetchNextPage={groups.active.fetchNextPage}
                          count={groups.active.items.length}
                        />
                      </div>
                    )}
                  </section>
                )}

              {visibleGroups.includes("failed") &&
                (groups.failed.total > 0 || Boolean(groups.failed.error) || statusFilter === "failed") && (
                  <section data-runs-group="failed" aria-label={workbenchText.runsGroupFailed}>
                    <GroupSectionHeader label={workbenchText.runsGroupFailed} count={groups.failed.total} />
                    {groups.failed.error && (
                      <div className="px-4 py-2">
                        <LoadError resource="runs" error={groups.failed.error} onRetry={groups.failed.retry} />
                      </div>
                    )}
                    {groups.failed.items.map((run) => (
                      <RunTableRow
                        key={run.id}
                        run={run}
                        bot={run.botID ? botsByID.get(run.botID) : undefined}
                        isQueued={false}
                        isUnrecorded={groups.failed.unrecordedIDs.has(run.id)}
                        onOpen={() => openRun(run.id)}
                      />
                    ))}
                    {groups.failed.hasNextPage && (
                      <div className="border-b border-border-subtle px-4 py-2">
                        <LoadMore
                          hasNextPage={groups.failed.hasNextPage}
                          isFetchingNextPage={groups.failed.isFetchingNextPage}
                          fetchNextPage={groups.failed.fetchNextPage}
                          count={groups.failed.items.length}
                        />
                      </div>
                    )}
                  </section>
                )}

              {visibleGroups.includes("done") &&
                (groups.done.total > 0 || Boolean(groups.done.error) || statusFilter === "done") && (
                  <section data-runs-group="done" aria-label={workbenchText.runsGroupDone}>
                    {statusFilter === "done" || doneAutoExpanded ? (
                      <GroupSectionHeader label={workbenchText.runsGroupDone} count={groups.done.total} />
                    ) : (
                      <div className="px-4 pb-1">
                        <CollapsibleGroupBar
                          label={workbenchText.runsGroupDone}
                          count={groups.done.total}
                          expanded={doneExpanded}
                          hint={workbenchText.runsGroupDoneHint}
                          testAttr="runs-done"
                          onToggle={toggleDoneExpanded}
                        />
                      </div>
                    )}

                    {!doneExpanded && groups.done.error && (
                      <div className="px-4 py-2">
                        <LoadError resource="runs" error={groups.done.error} onRetry={groups.done.retry} />
                      </div>
                    )}

                    {doneExpanded && (
                      <>
                        {groups.done.error && (
                          <div className="px-4 py-2">
                            <LoadError resource="runs" error={groups.done.error} onRetry={groups.done.retry} />
                          </div>
                        )}
                        {groups.done.isPending ? (
                          <div className="grid gap-1.5 px-4 py-3">
                            <Skeleton className="h-12" />
                            <Skeleton className="h-12" />
                          </div>
                        ) : groups.done.items.length === 0 ? (
                          !groups.done.error && (
                            <div className="border-b border-border-subtle px-4 py-4 text-center text-xs text-muted-foreground">
                              {doneHideQuiet && groups.done.total > 0
                                ? workbenchText.runsQuietHiddenEmpty
                                : runsText.noMatchingRuns}
                            </div>
                          )
                        ) : (
                          groups.done.items.map((run) => (
                            <RunTableRow
                              key={run.id}
                              run={run}
                              bot={run.botID ? botsByID.get(run.botID) : undefined}
                              isQueued={false}
                              isUnrecorded={groups.done.unrecordedIDs.has(run.id)}
                              onOpen={() => openRun(run.id)}
                            />
                          ))
                        )}

                        {groups.done.hasNextPage && (
                          <div className="border-b border-border-subtle px-4 py-2">
                            <LoadMore
                              hasNextPage={groups.done.hasNextPage}
                              isFetchingNextPage={groups.done.isFetchingNextPage}
                              fetchNextPage={groups.done.fetchNextPage}
                              count={groups.done.items.length}
                            />
                          </div>
                        )}

                        <div
                          data-runs-quiet-tail=""
                          className="flex items-center justify-between border-b border-border-subtle bg-sidebar/35 px-4 py-2 text-xs text-muted-foreground"
                        >
                          <span>
                            {doneHideQuiet
                              ? workbenchText.runsQuietTailHidden
                              : workbenchText.runsQuietTailShown}
                          </span>
                          <button
                            type="button"
                            onClick={() =>
                              setParams({
                                view,
                                botID,
                                q: debouncedQ || undefined,
                                hideQuiet: doneHideQuiet ? false : undefined,
                                automationID,
                                originKind,
                                status: statusFilter === "all" ? undefined : RUN_GROUP_STATUS[statusFilter],
                                source,
                              })
                            }
                            className="rounded-control px-2 py-1 font-medium text-primary transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
                          >
                            {doneHideQuiet ? workbenchText.runsShowQuietBtn : workbenchText.runsHideQuietBtn}
                          </button>
                        </div>
                      </>
                    )}
                  </section>
                )}
            </div>
          )}
        </div>
      </section>
    </AutomationWorkbenchLayout>
  );
}
