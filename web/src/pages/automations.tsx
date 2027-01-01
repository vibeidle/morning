import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import {
  AlertCircle,
  Ban,
  CheckCircle2,
  Copy,
  FlaskConical,
  ListChecks,
  Loader2,
  MessageSquare,
  MoreHorizontal,
  PauseCircle,
  Play,
  Plus,
  Puzzle,
  RotateCw,
} from "lucide-react";
import { Fragment, useMemo, useState } from "react";
import { toast } from "sonner";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import { AutomationTrialDrawer } from "@/components/automations/automation-trial-drawer";
import { AutomationsFilterRail } from "@/components/automations/automations-rail";
import {
  GroupSectionHeader,
  WorkbenchTableToolbar,
  WorkbenchToolbarNewButton,
} from "@/components/automations/workbench-ui";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { LoadMore } from "@/components/common";
import {
  PluginDetachBotDialog,
  PluginDetachRuleDialog,
  PluginForkDialog,
} from "@/components/plugins/plugin-dialogs";
import { SourceScope } from "@/components/source-scope";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Automation, type Page as ListPage, type Principal, type Schemas } from "@/lib/api";
import {
  actionKindLabel,
  actionSummaryText,
  automationFunctionsQuery,
  automationKeys,
  countRulesByFilters,
  eventSourceUnavailableText,
  isCompletedOnceRule,
  isReactiveTrigger,
  matchesRuleFilter,
  normalizePermissionMode,
  normalizePermissionModeFilter,
  normalizeRuleFilter,
  normalizeRuleSourceFilter,
  orderFilteredAutomations,
  permissionModeLabel,
  ruleMatchesBot,
  ruleMatchesPermission,
  ruleMatchesQuery,
  ruleMatchesSource,
  useStartRun,
  type PermissionModeFilter,
  type RuleFilter,
  type RuleSourceFilter,
} from "@/lib/automations";
import { botKeys, useBots } from "@/lib/bots";
import { pluginDetailQuery, pluginKeys } from "@/lib/plugins";
import { compact, useCursorList } from "@/lib/query";
import { isActiveStatus } from "@/lib/runs";
import { formatSchedule } from "@/lib/schedule";
import { cn, formatDateTime, formatRelative } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { liveCopy } from "@/locales/operations-copy";
import { outboxText } from "@/locales/outbox";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

const automationsRoute = getRouteApi("/app/automations");

const RULES_GRID_COLS =
  "grid-cols-[30px_minmax(0,1fr)_84px_28px] @[740px]/table:grid-cols-[30px_minmax(0,1fr)_132px_156px_84px_150px_28px]";

function PermissionBadge({ mode }: { mode?: string }) {
  const normalized = normalizePermissionMode(mode);
  const tone = normalized === "full_access" ? "warning" : normalized === "read_only" ? "neutral" : "primary";
  return (
    <Badge tone={tone} className="px-1.5 py-0 text-[10.5px] whitespace-nowrap">
      {permissionModeLabel(normalized)}
    </Badge>
  );
}

function LastRunCell({ task }: { task: Automation }) {
  const last = task.lastRun;
  if (!last) {
    return (
      <span data-last-run-status="none" className="text-xs text-faint">
        {workbenchText.rulesLastRunNever}
      </span>
    );
  }
  const active = isActiveStatus(last.status);
  const failed =
    last.status === "failed" ||
    last.status === "partial" ||
    last.status === "evicted" ||
    last.status === "interrupted";
  const canceled = last.status === "canceled";
  const timeText = formatRelative(last.startedAt);
  const statusLabel = canceled
    ? workbenchText.rulesLastRunCanceled
    : failed
      ? last.status === "partial"
        ? workbenchText.rulesLastRunPartial
        : last.status === "interrupted"
          ? workbenchText.rulesLastRunInterrupted
          : workbenchText.rulesLastRunFailed
      : active
        ? workbenchText.rulesLastRunRunning
        : "";
  const label = [statusLabel, timeText].filter(Boolean).join(" · ") || last.status;
  return (
    <span
      data-last-run-status={last.status}
      className="inline-flex min-w-0 items-center gap-1.5 text-xs tabular"
    >
      {active ? (
        <Loader2 className="size-3 shrink-0 animate-spin text-primary" aria-hidden />
      ) : failed ? (
        <AlertCircle className="size-3 shrink-0 text-destructive" aria-hidden />
      ) : canceled ? (
        <Ban className="size-3 shrink-0 text-muted-foreground" aria-hidden />
      ) : (
        <CheckCircle2 className="size-3 shrink-0 text-success" aria-hidden />
      )}
      <span className={cn("truncate", failed ? "text-destructive" : "text-muted-foreground")}>
        {label}
      </span>
    </span>
  );
}

export default function AutomationsPage() {
  useLocale();
  const routeSearch = automationsRoute.useSearch();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const filter: RuleFilter = normalizeRuleFilter(routeSearch.filter);
  const sourceFilter: RuleSourceFilter = normalizeRuleSourceFilter(routeSearch.source);
  const permFilter: PermissionModeFilter = normalizePermissionModeFilter(routeSearch.perm);
  const botFilter = routeSearch.botID ?? "";
  const [keyword, setKeyword] = useState(routeSearch.q ?? "");
  const [trialTask, setTrialTask] = useState<Automation>();
  const [runningIDs, setRunningIDs] = useState<Set<string>>(() => new Set());
  const [togglingIDs, setTogglingIDs] = useState<Set<string>>(() => new Set());
  const [copyLoadingID, setCopyLoadingID] = useState<string | null>(null);
  const [detachRuleTarget, setDetachRuleTarget] = useState<{ ownerPlugin: string; task: Automation } | null>(null);
  const [detachBotTarget, setDetachBotTarget] = useState<{
    ownerPlugin: string;
    botID: string;
    group: Schemas["http.PluginAutomationGroupResp"];
  } | null>(null);
  const [forkPluginName, setForkPluginName] = useState<string | null>(null);

  const requestCopyRule = async (task: Automation) => {
    if (!task.ownerPlugin) return;
    setCopyLoadingID(task.id);
    try {
      const detail = await queryClient.fetchQuery({
        ...pluginDetailQuery(task.ownerPlugin),
        staleTime: 0,
      });
      if (detail.loadError) {
        toast.error(pt("AutoNoCopyLoadError"));
        return;
      }
      if (detail.approvalRequired) {
        toast.error(pt("AutoNoCopyPending"));
        return;
      }
      if (!detail.enabled) {
        toast.error(pt("AutoNoCopyDisabled"));
        return;
      }
      if (task.suspended) {
        toast.error(pt("AutoNoCopySuspended"));
        return;
      }
      if (task.botID) {
        const group = detail.automationGroups.find((g) => g.bot.id === task.botID);
        if (!group) {
          toast.error(pt("AutoImpactLoadError"));
          return;
        }
        setDetachBotTarget({ ownerPlugin: task.ownerPlugin, botID: task.botID, group });
      } else {
        setDetachRuleTarget({ ownerPlugin: task.ownerPlugin, task });
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setCopyLoadingID(null);
    }
  };

  const start = useStartRun();

  const { data: me } = useQuery<Principal | null>({
    queryKey: ["me"],
    queryFn: async () => null,
    enabled: false,
  });
  const botsQuery = useBots(Boolean(me?.admin));
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const botsByID = useMemo(() => new Map(bots.map((b) => [b.id, b] as const)), [bots]);

  const automations = useCursorList<Automation>(automationKeys.list(), (after) =>
    unwrap<ListPage<Automation>>(
      client.GET("/api/v1/automations", { params: { query: compact({ after, limit: 100 }) } }),
    ),
  );

  const packages = useQuery({
    ...automationFunctionsQuery(),
    enabled: automations.items.some(
      (task) => (!task.action.kind || task.action.kind === "tool") && !!task.action.tool,
    ),
  });
  const owners = useMemo(
    () => new Map<string, string>(packages.data?.flatMap((pkg) => (pkg.tools ?? []).map((fn) => [fn.name, pkg.name] as const))),
    [packages.data],
  );

  const botScopedItems = useMemo(
    () => automations.items.filter((item) => ruleMatchesBot(item, botFilter)),
    [automations.items, botFilter],
  );

  const counts = useMemo(() => countRulesByFilters(botScopedItems), [botScopedItems]);

  const filteredRules = useMemo(
    () =>
      orderFilteredAutomations(
        botScopedItems.filter(
          (item) =>
            matchesRuleFilter(item, filter) &&
            ruleMatchesSource(item, sourceFilter) &&
            ruleMatchesPermission(item, permFilter) &&
            ruleMatchesQuery(item, keyword, owners),
        ),
        filter,
      ),
    [botScopedItems, filter, sourceFilter, permFilter, keyword, owners],
  );

  const listSearch = useMemo(
    () =>
      compact({
        filter: filter === "all" ? undefined : filter,
        source: sourceFilter === "all" ? undefined : sourceFilter,
        perm: permFilter || undefined,
        botID: botFilter || undefined,
        q: keyword.trim() || undefined,
      }),
    [filter, sourceFilter, permFilter, botFilter, keyword],
  );

  const openRule = (automationID: string) => {
    void navigate({
      to: "/automations/$automationID",
      params: { automationID },
      search: listSearch,
    });
  };

  const openNewRule = () =>
    void navigate({
      to: "/automations/new",
      search: botFilter && botFilter !== "__standalone__" ? { botID: botFilter } : {},
    });

  const updateParams = (next: {
    filter?: RuleFilter;
    source?: RuleSourceFilter;
    perm?: PermissionModeFilter;
    botID?: string;
    q?: string;
  }) => {
    void navigate({
      to: "/automations",
      search: compact({
        filter: next.filter && next.filter !== "all" ? next.filter : undefined,
        source: next.source && next.source !== "all" ? next.source : undefined,
        perm: next.perm || undefined,
        botID: next.botID || undefined,
        q: next.q?.trim() || undefined,
      }),
      replace: true,
    });
  };

  const toggleRowEnabled = async (task: Automation, checked: boolean) => {
    setTogglingIDs((prev) => new Set(prev).add(task.id));
    try {
      const saved = await unwrap<Automation>(
        client.PUT("/api/v1/automations/{automationID}", {
          params: { path: { automationID: task.id } },
          body: { enabled: checked },
        }),
      );
      queryClient.setQueryData(automationKeys.detail(task.id), saved);
      void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      toast.success(liveCopy(() => automationsText.saved));
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setTogglingIDs((prev) => {
        const next = new Set(prev);
        next.delete(task.id);
        return next;
      });
    }
  };

  const triggerRowRun = (task: Automation) => {
    setRunningIDs((prev) => new Set(prev).add(task.id));
    start.mutate(task.id, {
      onSettled: () => {
        setRunningIDs((prev) => {
          const next = new Set(prev);
          next.delete(task.id);
          return next;
        });
      },
    });
  };

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="automations"
        mode="list"
        headerTitle={automationsText.rulesAndSchedulesNav}
        headerMore={[
          {
            label: automationsText.configureWithChat,
            icon: MessageSquare,
            onClick: () =>
              void navigate({
                to: "/assistant",
                search: { prompt: automationsText.configureWithChatPrompt },
              }),
          },
          {
            label: outboxText.refresh,
            icon: RotateCw,
            disabled: automations.isFetching,
            onClick: () => void automations.refetch(),
          },
        ]}
        filterSections={
          <AutomationsFilterRail
            filter={filter}
            sourceFilter={sourceFilter}
            permissionFilter={permFilter}
            botFilter={botFilter}
            bots={bots}
            counts={counts}
            onSelectFilter={(next) => updateParams({ filter: next, source: sourceFilter, perm: permFilter, botID: botFilter, q: keyword })}
            onSelectSource={(next) => updateParams({ filter, source: next, perm: permFilter, botID: botFilter, q: keyword })}
            onSelectPermission={(next) => updateParams({ filter, source: sourceFilter, perm: next, botID: botFilter, q: keyword })}
            onSelectBot={(next) => updateParams({ filter, source: sourceFilter, perm: permFilter, botID: next, q: keyword })}
          />
        }
      >
        <section aria-label={automationsText.rulesAndSchedulesNav} className="flex min-h-0 flex-1 flex-col overflow-hidden">
          <WorkbenchTableToolbar
            searchValue={keyword}
            onSearchChange={setKeyword}
            searchPlaceholder={workbenchText.rulesSearchPlaceholder}
            searchAriaLabel={workbenchText.rulesSearchAria}
            summary={formatMessage(workbenchText.rulesSummaryCount, { count: filteredRules.length })}
            action={
              <WorkbenchToolbarNewButton
                label={automationsText.guidedNewTitle}
                onClick={openNewRule}
              />
            }
          />

          <div data-automation-main-scroll="" className="@container/table min-h-0 flex-1 overflow-y-auto overscroll-contain">
            <div
              role="row"
              className={cn(
                "sticky top-0 z-10 grid h-8 items-center gap-x-2 border-b border-border-subtle bg-sidebar/95 px-4 text-[11px] font-medium text-muted-foreground backdrop-blur-xs",
                RULES_GRID_COLS,
              )}
            >
              <span aria-hidden />
              <span>{workbenchText.rulesColNameScope}</span>
              <span className="hidden @[740px]/table:block">{workbenchText.rulesColOwner}</span>
              <span className="hidden @[740px]/table:block">{workbenchText.rulesColTriggerNext}</span>
              <span>{workbenchText.rulesColPerm}</span>
              <span className="hidden @[740px]/table:block">{workbenchText.rulesColLastRun}</span>
              <span aria-hidden />
            </div>

            {automations.error ? (
              <div className="p-6">
                <LoadError resource="automations" error={automations.error} onRetry={automations.retry} />
              </div>
            ) : automations.isPending ? (
              <div className="grid gap-1.5 p-4">
                <Skeleton className="h-14" />
                <Skeleton className="h-14" />
                <Skeleton className="h-14" />
              </div>
            ) : filteredRules.length === 0 ? (
              <div className="py-12">
                <EmptyState
                  icon={<ListChecks />}
                  title={automations.items.length === 0 ? automationsText.noAutomationsYet : automationsText.noMatchingRules}
                  description={
                    automations.items.length === 0
                      ? automationsText.rulesHelp
                      : automationsText.noMatchingRulesHint
                  }
                  action={
                    automations.items.length === 0 ? (
                      <Button type="button" size="sm" onClick={openNewRule}>
                        <Plus className="size-3.5" aria-hidden />
                        {automationsText.guidedNewTitle}
                      </Button>
                    ) : undefined
                  }
                />
                {automations.hasNextPage && (
                  <div className="mt-4 flex justify-center">
                    <LoadMore {...automations} count={automations.items.length} />
                  </div>
                )}
              </div>
            ) : (
              <div role="table" aria-label={workbenchText.rulesTableAria} data-automations-table="">
                {(() => {
                  const renderRuleRow = (task: Automation) => {
                    const bot = task.botID ? botsByID.get(task.botID) : undefined;
                    const isReactive = isReactiveTrigger(task.trigger);
                    const showToggle = task.trigger !== "manual";
                    const isToggling = togglingIDs.has(task.id);
                    const isRunning = runningIDs.has(task.id);
                    const suspended = Boolean(task.suspended);
                    const closed = !task.enabled && !suspended && task.trigger !== "manual";
                    const completedOnce = isCompletedOnceRule(task);
                    const summary = actionSummaryText(task, owners);
                    const kindLabel = actionKindLabel(task.action.kind || "tool");
                    const sourceGap = eventSourceUnavailableText(task);
                    const sessionRules = task.sessionRules ?? [];
                    const scheduleLine = formatSchedule(task);
                    const nextRunLine = task.scheduleError
                      ? task.scheduleError
                      : completedOnce
                        ? workbenchText.rulesStatusCompleted
                        : task.enabled && !suspended && task.nextRunAt
                          ? formatDateTime(task.nextRunAt)
                          : "";

                    return (
                      <div
                        key={task.id}
                        role="row"
                        data-automation-row={task.id}
                        className={cn(
                          "grid min-h-[56px] items-center gap-x-2 border-b border-border-subtle px-4 transition-colors hover:bg-hover/65",
                          RULES_GRID_COLS,
                          (suspended || closed) && "opacity-75",
                        )}
                      >
                        <div className="flex items-center justify-center">
                          {showToggle ? (
                            <Switch
                              checked={task.enabled}
                              disabled={isToggling || suspended}
                              aria-label={formatMessage(task.enabled ? workbenchText.botsDisableAria : workbenchText.botsEnableAria, { name: task.name })}
                              onCheckedChange={(checked) => void toggleRowEnabled(task, checked)}
                            />
                          ) : (
                            <span className="text-xs text-faint" title={workbenchText.rulesManualTriggerTitle}>—</span>
                          )}
                        </div>

                        <button
                          type="button"
                          onClick={() => openRule(task.id)}
                          className="col-span-2 grid min-h-[56px] min-w-0 grid-cols-[minmax(0,1fr)_84px] items-center gap-x-2 py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring @[740px]/table:col-span-5 @[740px]/table:grid-cols-[minmax(0,1fr)_132px_156px_84px_150px]"
                        >
                          <span className="flex min-w-0 flex-col gap-0.5 pr-2">
                            <span className="flex min-w-0 flex-wrap items-center gap-1.5">
                              <span
                                className={cn(
                                  "truncate text-[13px] font-medium",
                                  suspended || closed
                                    ? "text-muted-foreground"
                                    : "text-foreground",
                                )}
                              >
                                {task.name}
                              </span>
                              {kindLabel && (
                                <Badge tone="neutral" className="px-1.5 py-0 text-[10.5px] font-normal whitespace-nowrap">
                                  {kindLabel}
                                </Badge>
                              )}
                              {suspended && (
                                <Badge tone="warning" className="gap-1 px-1.5 py-0 text-[10.5px] whitespace-nowrap">
                                  <PauseCircle className="size-3 shrink-0" aria-hidden />
                                  {workbenchText.rulesStatusSuspended}
                                </Badge>
                              )}
                              {closed && !completedOnce && (
                                <span className="text-[11px] text-muted-foreground whitespace-nowrap">
                                  {workbenchText.rulesStatusDisabled}
                                </span>
                              )}
                              {task.scheduleError && (
                                <Badge tone="warning" className="px-1 py-0 text-[10px] whitespace-nowrap">
                                  {workbenchText.rulesScheduleError}
                                </Badge>
                              )}
                            </span>
                            {(sessionRules.length > 0 || summary) && (
                              <span className="truncate text-[12px] text-muted-foreground">
                                {sessionRules.map((rule, idx) => (
                                  <Fragment key={`${rule.channelID}:${idx}`}>
                                    {idx > 0 && " · "}
                                    <SourceScope {...rule} />
                                  </Fragment>
                                ))}
                                {sessionRules.length > 0 && summary ? " · " : ""}
                                {summary}
                              </span>
                            )}
                            {sourceGap && (
                              <span data-event-source-gap="" className="truncate text-[11.5px] text-warning">
                                {sourceGap}
                              </span>
                            )}
                          </span>

                          <span className="hidden min-w-0 items-center gap-1.5 @[740px]/table:flex">
                            {task.ownerPlugin ? (
                              <>
                                <Puzzle className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                                <span className="truncate text-[12.5px] text-foreground">{task.ownerPlugin}</span>
                                <Badge tone="neutral" className="px-1 py-0 text-[10px] whitespace-nowrap">
                                  {workbenchText.rulesManagedByApp}
                                </Badge>
                              </>
                            ) : bot ? (
                              <>
                                <BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="xs" />
                                <span className="truncate text-[12.5px] text-foreground">{bot.name}</span>
                              </>
                            ) : (
                              <span className="truncate text-[12.5px] text-muted-foreground">{workbenchText.rulesStandalone}</span>
                            )}
                          </span>

                          <span className="hidden min-w-0 flex-col gap-0.5 @[740px]/table:flex">
                            <span className="truncate text-[12px] text-foreground">{scheduleLine}</span>
                            {nextRunLine && (
                              <span
                                className={cn(
                                  "truncate text-[11px] tabular",
                                  task.scheduleError ? "text-warning" : "text-muted-foreground",
                                )}
                              >
                                {nextRunLine}
                              </span>
                            )}
                          </span>

                          <span className="flex items-center">
                            <PermissionBadge mode={task.permissionMode} />
                          </span>

                          <span className="hidden min-w-0 items-center @[740px]/table:flex">
                            <LastRunCell task={task} />
                          </span>
                        </button>

                        <div className="flex items-center justify-end gap-0.5">
                          {isReactive ? (
                            <Button
                              type="button"
                              size="icon-sm"
                              variant="ghost"
                              aria-label={formatMessage(workbenchText.rulesTrialAria, { name: task.name })}
                              title={workbenchText.rulesTrialLabel}
                              disabled={suspended}
                              onClick={() => setTrialTask(task)}
                            >
                              <FlaskConical className="size-3.5" aria-hidden />
                            </Button>
                          ) : (
                            <Button
                              type="button"
                              size="icon-sm"
                              variant="ghost"
                              aria-label={formatMessage(workbenchText.rulesRunNowAria, { name: task.name })}
                              title={automationsText.runNow}
                              disabled={isRunning || suspended}
                              onClick={() => triggerRowRun(task)}
                            >
                              {isRunning ? (
                                <Loader2 className="size-3.5 animate-spin" aria-hidden />
                              ) : (
                                <Play className="size-3.5" aria-hidden />
                              )}
                            </Button>
                          )}
                          {task.ownerPlugin && (
                            <DropdownMenu>
                              <DropdownMenuTrigger asChild>
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={formatMessage(pt("MoreActionsFor"), { name: task.name })}
                                >
                                  <MoreHorizontal className="size-3.5" aria-hidden />
                                </Button>
                              </DropdownMenuTrigger>
                              <DropdownMenuContent align="end" className="w-44">
                                <DropdownMenuItem
                                  disabled={suspended || copyLoadingID === task.id}
                                  onSelect={() => void requestCopyRule(task)}
                                >
                                  <Copy /> {task.botID ? workbenchText.rulesCopyGroup : workbenchText.rulesCopySingle}
                                </DropdownMenuItem>
                                <DropdownMenuItem
                                  onSelect={() =>
                                    void navigate({
                                      to: "/settings/plugins/installed/$name",
                                      params: { name: task.ownerPlugin! },
                                      search: { tab: "automation" },
                                    })
                                  }
                                >
                                  <Puzzle /> {pt("ManagePlugins")}
                                </DropdownMenuItem>
                              </DropdownMenuContent>
                            </DropdownMenu>
                          )}
                        </div>
                      </div>
                    );
                  };

                  if (filter === "inactive") {
                    const completedOnce = filteredRules.filter(isCompletedOnceRule);
                    const otherInactive = filteredRules.filter((item) => !isCompletedOnceRule(item));
                    return (
                      <>
                        {otherInactive.length > 0 && (
                          <section data-other-inactive-group="">
                            <GroupSectionHeader label={workbenchText.rulesGroupInactiveOther} count={otherInactive.length} />
                            {otherInactive.map(renderRuleRow)}
                          </section>
                        )}
                        {completedOnce.length > 0 && (
                          <section data-completed-once-group="">
                            <GroupSectionHeader label={workbenchText.rulesGroupCompletedOnce} count={completedOnce.length} />
                            {completedOnce.map(renderRuleRow)}
                          </section>
                        )}
                      </>
                    );
                  }

                  return filteredRules.map(renderRuleRow);
                })()}
                {automations.hasNextPage && (
                  <div className="px-4 py-3">
                    <LoadMore {...automations} count={automations.items.length} />
                  </div>
                )}
              </div>
            )}
          </div>
        </section>
      </AutomationWorkbenchLayout>

      <AutomationTrialDrawer
        task={trialTask}
        open={Boolean(trialTask)}
        onOpenChange={(open) => {
          if (!open) setTrialTask(undefined);
        }}
      />

      <PluginDetachRuleDialog
        rule={
          detachRuleTarget
            ? { name: detachRuleTarget.task.name, actionKind: detachRuleTarget.task.action.kind }
            : null
        }
        onClose={() => setDetachRuleTarget(null)}
        onForkWholePlugin={() => {
          if (detachRuleTarget) setForkPluginName(detachRuleTarget.ownerPlugin);
        }}
        onConfirm={async () => {
          if (!detachRuleTarget) return;
          const res = await unwrap<Schemas["http.AutomationDetachResp"]>(
            client.POST("/api/v1/automations/{automationID}/detach", {
              params: { path: { automationID: detachRuleTarget.task.id } },
            }),
          );
          void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
          void queryClient.invalidateQueries({ queryKey: pluginKeys.detail(detachRuleTarget.ownerPlugin) });
          toast.success(pt("DetachDoneToast"), {
            action: {
              label: pt("DetachEditAction"),
              onClick: () =>
                void navigate({
                  to: "/automations/$automationID/edit",
                  params: { automationID: res.automation.id },
                }),
            },
          });
        }}
      />

      <PluginDetachBotDialog
        group={detachBotTarget?.group ?? null}
        onClose={() => setDetachBotTarget(null)}
        onForkWholePlugin={() => {
          if (detachBotTarget) setForkPluginName(detachBotTarget.ownerPlugin);
        }}
        onConfirm={async () => {
          if (!detachBotTarget) return;
          const res = await unwrap<Schemas["http.BotDetachResp"]>(
            client.POST("/api/v1/bots/{botID}/detach", {
              params: { path: { botID: detachBotTarget.botID } },
            }),
          );
          void queryClient.invalidateQueries({ queryKey: botKeys.all() });
          void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
          void queryClient.invalidateQueries({ queryKey: pluginKeys.detail(detachBotTarget.ownerPlugin) });
          toast.success(pt("DetachDoneToast"), {
            action: {
              label: pt("DetachEditAction"),
              onClick: () =>
                void navigate({
                  to: "/bots/$botID",
                  params: { botID: res.bot.id },
                  search: {},
                }),
            },
          });
        }}
      />

      <PluginForkDialog
        pluginName={forkPluginName}
        onClose={() => setForkPluginName(null)}
        onFork={async (newName) => {
          if (!forkPluginName) return;
          await unwrap(
            client.POST("/api/v1/plugins/{name}/fork", {
              params: { path: { name: forkPluginName } },
              body: { newName },
            }),
          );
          void queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
          toast.success(formatMessage(pt("ForkSucceeded"), { name: newName }));
          void navigate({ to: "/settings/plugins/installed/$name", params: { name: newName }, search: {} });
        }}
      />
    </>
  );
}
