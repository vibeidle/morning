import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, Link, useNavigate } from "@tanstack/react-router";
import {
  Activity,
  AlertTriangle,
  Bot,
  ChevronDown,
  ChevronRight,
  ExternalLink,
  FileText,
  LayoutDashboard,
  Pause,
  RotateCcw,
  Send,
  ShieldAlert,
  Table2,
  Trash2,
} from "lucide-react";
import { lazy, Suspense, useMemo, useState } from "react";
import { toast } from "sonner";
import {
  AutomationWorkbenchLayout,
  useDetailEscapeBack,
} from "@/components/automations/automation-shell";
import { RunsFilterRail } from "@/components/automations/runs-rail";
import { DetailBackBreadcrumb, DetailStepper } from "@/components/automations/workbench-ui";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { CopyButton, LoadMore, StatusBadge, holdReasonLabels } from "@/components/common";
import { RunTraceSection } from "@/components/runs/run-activity-stream";
import { SourceScope } from "@/components/source-scope";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, Code, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { Input } from "@/components/ui/form";
import {
  client,
  errorMessage,
  unwrap,
  type Page as ListPage,
  type Principal,
  type RunDetail,
  type StepRun,
  type TraceArtifact,
} from "@/lib/api";
import {
  automationDetailQuery,
  isReactiveTrigger,
  normalizePermissionMode,
  permissionModeLabel,
  useStartRun,
} from "@/lib/automations";
import { useBots } from "@/lib/bots";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import { compact } from "@/lib/query";
import {
  buildRetryGapsPrompt,
  isActiveStatus,
  markRunGroupExpanded,
  originLabel,
  resolveRunGroupForStatus,
  resolveRunsStatusFilter,
  resolveRunsWorkbenchView,
  RUN_GROUP_STATUS,
  runKeys,
  runTitle,
  useContinueRun,
  useLiveNow,
  useRunDetail,
  useRunGroup,
  useRunTrace,
  type RunGroupID,
  type RunsStatusFilter,
  type RunsWorkbenchView,
} from "@/lib/runs";
import { cn, formatDateTime, formatDuration, prettyJSON } from "@/lib/utils";
import { object } from "@/lib/library";
import { MorningRefsBoundary, RefsProvider } from "@/lib/library-refs";
import { eventsText } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { runsText } from "@/locales/runs";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

const runRoute = getRouteApi("/app/runs/$runID");
const Markdown = lazy(() => import("@/components/markdown"));
const emptyRefTexts: readonly (string | undefined)[] = [];

const RERUNNABLE_STATUSES = new Set(["failed", "partial", "interrupted", "evicted"]);

function ReportMarkdown({
  text,
  variant = "document",
  className,
  libraryLinks,
  refs,
  resolveLibraryPaths,
  resolveMissingRefs = true,
  fallbackClassName,
}: {
  text: string;
  variant?: "document" | "prose";
  className?: string;
  libraryLinks?: TraceArtifact["links"];
  refs?: TraceArtifact["refs"];
  resolveLibraryPaths?: boolean;
  resolveMissingRefs?: boolean;
  fallbackClassName?: string;
}) {
  const texts = useMemo(() => (resolveMissingRefs ? [text] : emptyRefTexts), [resolveMissingRefs, text]);
  return (
    <RefsProvider refs={refs}>
      <MorningRefsBoundary texts={texts}>
        <Suspense fallback={<p className={cn("min-w-0 max-w-full whitespace-pre-wrap break-words wrap-anywhere text-sm", fallbackClassName)}>{text}</p>}>
          <Markdown
            text={text}
            variant={variant}
            className={className}
            libraryLinks={libraryLinks}
            refs={refs}
            resolveLibraryPaths={resolveLibraryPaths}
          />
        </Suspense>
      </MorningRefsBoundary>
    </RefsProvider>
  );
}

function replyOutboxOf(output: unknown): { outboxID: string; status?: string } | undefined {
  if (typeof output !== "object" || output === null) return undefined;
  const value = output as { outboxID?: unknown; status?: unknown };
  if (typeof value.outboxID !== "string" || !value.outboxID) return undefined;
  return { outboxID: value.outboxID, status: typeof value.status === "string" ? value.status : undefined };
}

function artifactLibrarySearch(artifact: Pick<TraceArtifact, "nodeID" | "path">): Record<string, string> {
  return artifact.nodeID ? { nodeID: artifact.nodeID } : { path: artifact.path };
}

function runStatusPresentation(status: string): { label: string; colorClass: string } {
  switch (status) {
    case "running":
    case "claimed":
      return { label: workbenchText.runsDetailStatusRunning, colorClass: "text-primary" };
    case "queued":
      return { label: shared.statusQueued, colorClass: "text-sidebar-foreground" };
    case "succeeded":
      return { label: shared.statusSucceeded, colorClass: "text-success" };
    case "failed":
      return { label: shared.statusFailed, colorClass: "text-destructive" };
    case "partial":
      return { label: shared.statusPartial, colorClass: "text-warning" };
    case "interrupted":
      return { label: shared.statusInterrupted, colorClass: "text-warning" };
    case "evicted":
      return { label: shared.statusEvicted, colorClass: "text-warning" };
    case "canceled":
      return { label: shared.statusCanceled, colorClass: "text-muted-foreground" };
    default:
      return { label: status, colorClass: "text-muted-foreground" };
  }
}

function ArtifactsStrip({ artifacts }: { artifacts: TraceArtifact[] }) {
  if (artifacts.length === 0) return null;
  return (
    <section aria-label={runsText.outputsCard} className="flex flex-wrap items-center gap-2">
      {artifacts.map((art) => {
        const Icon = art.kind === "table" ? Table2 : art.kind === "dashboard" ? LayoutDashboard : FileText;
        return (
          <Link
            key={`${art.kind}:${art.nodeID || art.path}`}
            to="/library"
            search={artifactLibrarySearch(art) as never}
            data-run-artifact={art.path}
            title={art.path}
            className="group inline-flex max-w-full min-w-0 items-center gap-1.5 rounded-full bg-muted/65 px-2.5 py-1 text-xs text-foreground transition-colors hover:bg-hover"
          >
            <Icon aria-hidden className="size-3.5 shrink-0 text-muted-foreground group-hover:text-primary" />
            <span className="min-w-0 truncate font-medium">{art.name}</span>
            {art.isPrimary && (
              <Badge tone="primary" className="shrink-0 px-1.5 py-0 text-[10px]">
                {runsText.primaryReportBadge}
              </Badge>
            )}
            {art.kind === "table" && (
              <Badge
                tone={(art.rowCount ?? 0) > 0 ? "neutral" : "warning"}
                className="shrink-0 px-1.5 py-0 text-[10px] tabular"
              >
                {(art.rowCount ?? 0) > 0
                  ? formatMessage(runsText.artifactRowsBadge, { count: art.rowCount ?? 0 })
                  : runsText.artifactRowsZeroBadge}
              </Badge>
            )}
            <ExternalLink aria-hidden className="size-3 shrink-0 text-faint group-hover:text-foreground" />
          </Link>
        );
      })}
    </section>
  );
}

function StepTimelineRow({ step: summary, runTitle: titleText }: { step: StepRun; runTitle: string }) {
  const [expanded, setExpanded] = useState(false);
  const [page, setPage] = useState(1);

  const detail = useQuery({
    queryKey: runKeys.step(summary.id, page),
    enabled: expanded,
    queryFn: () =>
      unwrap<StepRun>(
        client.GET("/api/v1/stepruns/{stepID}", {
          params: { path: { stepID: summary.id }, query: page > 1 ? { outputPage: page } : {} },
        }),
      ),
  });

  const step = detail.data ?? summary;
  const output = detail.data?.output as { page?: number; totalPages?: number } | undefined;
  const totalPages = typeof output?.totalPages === "number" ? output.totalPages : 0;
  const reply = replyOutboxOf(detail.data?.output);

  return (
    <li className="min-w-0">
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => setExpanded((prev) => !prev)}
        className="flex w-full items-center gap-2.5 px-3 py-2 text-left text-[12.5px] transition-colors hover:bg-hover"
      >
        <span className="min-w-0 flex-1 truncate font-medium text-foreground">{summary.name}</span>
        <StatusBadge status={summary.status} className="shrink-0 whitespace-nowrap" />
        <span className="shrink-0 text-[11.5px] text-muted-foreground tabular whitespace-nowrap">
          {formatDuration(summary.startedAt, summary.finishedAt, isActiveStatus(summary.status))}
        </span>
        {expanded ? (
          <ChevronDown aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        ) : (
          <ChevronRight aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        )}
      </button>

      {expanded && (
        <div className="grid gap-2.5 border-t border-border-subtle bg-muted/25 px-3 py-2.5 text-sm">
          {step.error && (
            <div role="alert" className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive wrap-anywhere">
              {step.error}
            </div>
          )}

          {!!step.agentSessions?.length && (
            <div className="grid gap-1.5">
              {step.agentSessions.map((a) => (
                <Link
                  key={a.inputEntryID}
                  to="/agent-sessions/$agentSessionID"
                  params={{ agentSessionID: a.sessionID ?? "" }}
                  search={{ inputEntryID: a.inputEntryID }}
                  state={{ recordTitle: titleText }}
                  className="inline-flex w-fit items-center gap-2 rounded-control px-2 py-1 text-xs font-medium text-primary hover:bg-hover"
                >
                  <Bot aria-hidden className="size-3.5 shrink-0" />
                  <span>{shared.agentRecord}</span>
                  <StatusBadge status={a.status} className="whitespace-nowrap" />
                </Link>
              ))}
            </div>
          )}

          {reply && (
            <Link
              to="/outbox/$outboxID"
              params={{ outboxID: reply.outboxID }}
              className="inline-flex w-fit items-center gap-2 rounded-control px-2 py-1 text-xs font-medium text-primary hover:bg-hover"
            >
              <Send aria-hidden className="size-3.5 shrink-0" />
              <span>{reply.status === "draft" ? runsText.draftAwaitingConfirmation : runsText.sendTask}</span>
            </Link>
          )}

          {detail.isPending ? (
            <Skeleton className="h-24" />
          ) : detail.error ? (
            <LoadError resource="step" error={detail.error} onRetry={() => detail.refetch()} />
          ) : detail.data ? (
            <div className="grid min-w-0 gap-3">
              <div className="grid gap-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">{runsText.input}</span>
                  {detail.data.input !== undefined && (
                    <CopyButton value={prettyJSON(detail.data.input)} label={shared.copy} className="size-6 text-faint hover:text-foreground" />
                  )}
                </div>
                {detail.data.input === undefined ? (
                  <span className="text-xs text-muted-foreground">{runsText.none}</span>
                ) : (
                  <Code className="max-h-64 border-0 bg-muted">{prettyJSON(detail.data.input)}</Code>
                )}
              </div>
              <div className="grid gap-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">{runsText.output}</span>
                  <div className="flex items-center gap-2">
                    {totalPages > 1 && (
                      <span className="flex items-center gap-2 text-xs text-muted-foreground tabular">
                        <Button variant="outline" size="sm" disabled={page <= 1} onClick={() => setPage((p) => p - 1)}>
                          {runsText.previousPage}
                        </Button>
                        {page} / {totalPages}
                        <Button variant="outline" size="sm" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>
                          {runsText.nextPage}
                        </Button>
                      </span>
                    )}
                    {detail.data.output !== undefined && (
                      <CopyButton value={prettyJSON(detail.data.output)} label={shared.copy} className="size-6 text-faint hover:text-foreground" />
                    )}
                  </div>
                </div>
                {detail.data.output === undefined ? (
                  <span className="text-xs text-muted-foreground">{runsText.none}</span>
                ) : (
                  <Code className="max-h-64 border-0 bg-muted">{prettyJSON(detail.data.output)}</Code>
                )}
              </div>
            </div>
          ) : null}
        </div>
      )}
    </li>
  );
}

function StepsTimeline({ run, title }: { run: RunDetail; title: string }) {
  const more = useInfiniteQuery({
    queryKey: runKeys.steps(run.id, run.stepsPagination?.after_cursor),
    enabled: false,
    initialPageParam: run.stepsPagination?.after_cursor,
    queryFn: ({ pageParam }) =>
      unwrap<ListPage<StepRun>>(
        client.GET("/api/v1/runs/{runID}/steps", {
          params: { path: { runID: run.id }, query: { after: pageParam, limit: 200 } },
        }),
      ),
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });
  const extra = more.data?.pages.flatMap((p) => p.items ?? []) ?? [];
  const steps = [...(run.steps ?? []), ...extra];
  const hasMore = more.data ? more.hasNextPage : !!run.stepsPagination?.has_more_after;

  return (
    <section className="grid min-w-0 gap-2">
      <h2 className="text-xs font-semibold text-foreground">{runsText.steps}</h2>
      {steps.length === 0 ? (
        <EmptyState title={runsText.noStepsYet} className="rounded-lg border border-border-subtle py-6" />
      ) : (
        <ol className="divide-y divide-border-subtle overflow-hidden rounded-lg border border-border-subtle bg-background">
          {steps.map((s) => (
            <StepTimelineRow key={s.id} step={s} runTitle={title} />
          ))}
        </ol>
      )}
      <LoadMore
        hasNextPage={hasMore}
        isFetchingNextPage={more.isFetching}
        count={steps.length}
        fetchNextPage={() => (more.data ? more.fetchNextPage() : more.refetch())}
      />
    </section>
  );
}

export default function RunDetailPage() {
  useLocale();
  const { data: me } = useQuery<Principal | null>({
    queryKey: ["me"],
    queryFn: async () => null,
    enabled: false,
  });
  const isAdmin = Boolean(me?.admin);
  const { runID } = runRoute.useParams();
  const search = runRoute.useSearch();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const run = useRunDetail(runID);
  const activeRun = isActiveStatus(run.data?.status);
  const trace = useRunTrace(runID, { active: activeRun, detail: run.data });
  const liveNow = useLiveNow(activeRun);
  const [deleting, setDeleting] = useState(false);
  const [followUpPrompt, setFollowUpPrompt] = useState("");
  const [continueError, setContinueError] = useState("");
  const continueRun = useContinueRun(runID);
  const startRun = useStartRun();

  const botsQuery = useBots(isAdmin);
  const bots = botsQuery.data ?? [];

  const view: RunsWorkbenchView = resolveRunsWorkbenchView(search.view);
  const botID = search.botID ?? "";
  const statusFilter: RunsStatusFilter = resolveRunsStatusFilter(search.status);
  const source: "automation" | "chat" | "direct" | undefined =
    search.source === "automation" || search.source === "chat" || search.source === "direct"
      ? search.source
      : undefined;

  const doneHideQuiet = search.hideQuiet !== false;

  const listSearch = useMemo(
    () =>
      compact({
        view: view === "all" ? undefined : view,
        botID: botID || undefined,
        q: search.q || undefined,
        hideQuiet: doneHideQuiet ? undefined : false,
        automationID: search.automationID || undefined,
        originKind: search.originKind || undefined,
        status: statusFilter === "all" ? undefined : RUN_GROUP_STATUS[statusFilter],
        source,
      }),
    [view, botID, search.q, doneHideQuiet, search.automationID, search.originKind, statusFilter, source],
  );

  const [lockedGroupForRun, setLockedGroupForRun] = useState<{ runID: string; group: RunGroupID } | null>(null);
  if (statusFilter === "all" && run.data?.id === runID && run.data?.status && lockedGroupForRun?.runID !== runID) {
    setLockedGroupForRun({ runID, group: resolveRunGroupForStatus(run.data.status) });
  }

  const stepGroup: RunGroupID =
    statusFilter !== "all"
      ? statusFilter
      : lockedGroupForRun?.runID === runID
        ? lockedGroupForRun.group
        : run.data?.status
          ? resolveRunGroupForStatus(run.data.status)
          : "active";

  const groupFilters = useMemo(
    () => ({
      view: view === "all" ? undefined : view,
      botID: botID || undefined,
      q: search.q || undefined,
      automationID: search.automationID || undefined,
      originKind: search.originKind || undefined,
      source,
    }),
    [view, botID, search.q, search.automationID, search.originKind, source],
  );

  const groupEnabled = isAdmin && Boolean(statusFilter !== "all" || run.data);
  const activeGroup = useRunGroup("active", groupFilters, {
    expanded: stepGroup === "active",
    enabled: groupEnabled,
  });
  const failedGroup = useRunGroup("failed", groupFilters, {
    expanded: stepGroup === "failed",
    enabled: groupEnabled,
  });
  const doneGroup = useRunGroup("done", groupFilters, {
    expanded: stepGroup === "done",
    hideQuiet: doneHideQuiet,
    enabled: groupEnabled,
  });

  const groupQuery =
    stepGroup === "active" ? activeGroup : stepGroup === "failed" ? failedGroup : doneGroup;
  const railCounts = isAdmin
    ? {
        all: activeGroup.total + failedGroup.total + doneGroup.total,
        active: activeGroup.total,
        failed: failedGroup.total,
        done: doneGroup.total,
      }
    : undefined;

  const groupItems = groupQuery.items;
  const currentIndex = groupItems.findIndex((item) => item.id === runID);
  const outOfList = isAdmin && Boolean(run.data) && !groupQuery.isPending && currentIndex < 0;

  const isRerunnableStatus = Boolean(run.data?.status && RERUNNABLE_STATUSES.has(run.data.status));
  const linkedAutomation = useQuery({
    ...automationDetailQuery(run.data?.automationID ?? ""),
    enabled: Boolean(run.data?.automationID && isRerunnableStatus),
  });

  const handleBack = () => {
    if (stepGroup === "done") {
      markRunGroupExpanded("done");
    }
    void navigate({ to: "/runs", search: listSearch });
  };

  useDetailEscapeBack(handleBack, true);

  const stepToIndex = (nextIdx: number) => {
    const target = groupItems[nextIdx];
    if (!target?.id) return;
    void navigate({
      to: "/runs/$runID",
      params: { runID: target.id },
      search: listSearch,
      replace: true,
    });
  };

  const rail = (
    <RunsFilterRail
      statusFilter={statusFilter}
      view={view}
      botID={botID}
      bots={bots}
      counts={railCounts}
      onSelectStatus={(next) =>
        void navigate({
          to: "/runs",
          search: compact({
            ...listSearch,
            status: next === "all" ? undefined : RUN_GROUP_STATUS[next],
          }),
        })
      }
      onSelectView={(nextView) =>
        void navigate({
          to: "/runs",
          search: compact({
            ...listSearch,
            view: nextView === "all" ? undefined : nextView,
            status: nextView === "reports" ? undefined : listSearch.status,
          }),
        })
      }
      onSelectBot={(nextBotID) =>
        void navigate({
          to: "/runs",
          search: compact({
            ...listSearch,
            botID: nextBotID || undefined,
          }),
        })
      }
    />
  );

  const submitContinuation = (promptText: string, clearInput: boolean) => {
    const trimmed = promptText.trim();
    if (!trimmed || continueRun.isPending) return;
    setContinueError("");
    continueRun.mutate(
      { prompt: trimmed },
      {
        onSuccess: (nextRun) => {
          if (clearInput) setFollowUpPrompt("");
          toast.success(liveCopy(() => runsText.continueRunStarted));
          void navigate({ to: "/runs/$runID", params: { runID: nextRun.id }, search: listSearch });
        },
        onError: (err) => {
          const msg = errorMessage(err);
          setContinueError(msg);
          toast.error(msg);
        },
      },
    );
  };

  const cancel = useMutation({
    mutationFn: () => unwrap(client.POST("/api/v1/runs/{runID}/cancel", { params: { path: { runID } } })),
    onSuccess: () => {
      toast.success(liveCopy(() => runsText.cancellationRequestedCompletedToolActions));
      void queryClient.invalidateQueries({ queryKey: runKeys.detail(runID) });
      void queryClient.invalidateQueries({ queryKey: runKeys.trace(runID) });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  if (run.isPending) {
    return (
      <AutomationWorkbenchLayout
        activeView="runs"
        mode="detail"
        headerTitle={runsText.runs}
        headerBreadcrumb={<DetailBackBreadcrumb listLabel={runsText.runs} title={workbenchText.loadingEllipsis} onBack={handleBack} />}
        filterSections={rail}
      >
        <div className="min-h-0 flex-1 overflow-y-auto px-6 py-7 sm:px-10">
          <div className="mx-auto grid max-w-(--doc-width) gap-4">
            <Skeleton className="h-32" />
            <Skeleton className="h-64" />
          </div>
        </div>
      </AutomationWorkbenchLayout>
    );
  }
  if (run.error || !run.data) {
    return (
      <AutomationWorkbenchLayout
        activeView="runs"
        mode="detail"
        headerTitle={runsText.runs}
        headerBreadcrumb={<DetailBackBreadcrumb listLabel={runsText.runs} title={runsText.runs} onBack={handleBack} />}
        filterSections={rail}
      >
        <div className="min-h-0 flex-1 overflow-y-auto px-6 py-7 sm:px-10">
          <div className="mx-auto max-w-(--doc-width)">
            <LoadError resource="run" error={run.error} onRetry={() => run.refetch()} />
          </div>
        </div>
      </AutomationWorkbenchLayout>
    );
  }

  const r = run.data;
  const matchedBot = r.botID ? bots.find((item) => item.id === r.botID) : undefined;
  const origin = trace.data?.run?.originSummary;
  const result = object(r.result);
  const rawLimitations = result.limitations;
  const validLimitations = Array.isArray(rawLimitations) && rawLimitations.every((line) => typeof line === "string");
  const limitations = validLimitations ? rawLimitations : [];
  const insertedRows =
    typeof r.insertedRows === "number" && Number.isFinite(r.insertedRows)
      ? r.insertedRows
      : typeof trace.data?.run?.insertedRows === "number" && Number.isFinite(trace.data.run.insertedRows)
        ? trace.data.run.insertedRows
        : undefined;
  const active = isActiveStatus(r.status);
  const isRunning = r.status === "running" || r.status === "claimed";
  const isQueued = r.status === "queued";
  const canRerun =
    isRerunnableStatus &&
    Boolean(r.automationID) &&
    Boolean(linkedAutomation.data) &&
    !isReactiveTrigger(linkedAutomation.data!.trigger);

  const config = object(r.config);
  const configAction = object(config.action);
  const title = origin?.automationName?.trim() || runTitle(r, r.config);
  const permissionTier = normalizePermissionMode(
    typeof config.permissionMode === "string" ? config.permissionMode : undefined,
  );
  const triggerSessionLabel = [origin?.channelName, origin?.sessionName].filter(Boolean).join(" · ");
  const durationLabel = formatDuration(r.startedAt, r.finishedAt, active, liveNow);
  const timeline = trace.data?.timeline ?? [];
  const artifacts = trace.data?.artifacts ?? [];
  const gaps = trace.data?.run?.gaps ?? [];
  const agentLoopSessionID = r.agentLoopSessionID || trace.data?.run?.agentLoopSessionID || "";
  const continuesRunID = r.continuesRunID || trace.data?.run?.continuesRunID || origin?.continuesRunID || "";
  const continuationPrompt =
    continuesRunID && typeof configAction.prompt === "string" && configAction.prompt.trim()
      ? configAction.prompt
      : "";
  const canContinue = !active && Boolean(agentLoopSessionID);
  const primaryReport = artifacts.find((art) => art.kind === "document" && art.isPrimary);
  const primaryReportText = primaryReport?.content?.trim() ? primaryReport.content : "";
  const resultJSON = r.resultSource ?? JSON.stringify(r.result);
  const executionReplyText = typeof result.text === "string" ? result.text : typeof result.summary === "string" ? result.summary : "";
  const unifiedReportText = primaryReport ? primaryReportText : executionReplyText;
  const showSeparateExecutionSummary =
    Boolean(primaryReport) &&
    Boolean(executionReplyText.trim()) &&
    executionReplyText.trim() !== primaryReportText.trim();
  const showRawResultDetails = !unifiedReportText && !showSeparateExecutionSummary && resultJSON !== undefined;
  const runFailed = r.status === "failed" || Boolean(r.error);
  const defaultExpandProcess = active || runFailed || !unifiedReportText;
  const startedText = formatDateTime(r.startedAt, true);
  const finishedText = formatDateTime(r.finishedAt, true);
  const sourceText = originLabel(origin?.originKind || r.originKind);
  const statusMeta = runStatusPresentation(r.status);

  const runningStepSuffix = isRunning
    ? r.totalSteps > 0
      ? formatMessage(workbenchText.runsStepOfTotal, { completed: r.completedSteps, total: r.totalSteps })
      : r.completedSteps > 0
        ? formatMessage(workbenchText.runsStepCompleted, { completed: r.completedSteps })
        : ""
    : "";

  const progressPct =
    isRunning && r.totalSteps > 0
      ? Math.min(100, Math.max(0, Math.round((r.completedSteps / r.totalSteps) * 100)))
      : 0;

  let timingText = "—";
  if (isQueued && !startedText) {
    timingText = workbenchText.runsSubQueued;
  } else if (active && startedText) {
    timingText = durationLabel
      ? formatMessage(workbenchText.runsTimingRunning, { start: startedText, duration: durationLabel })
      : formatMessage(workbenchText.runsTimingRunningNoDur, { start: startedText });
  } else if (startedText) {
    const baseRange = finishedText
      ? formatMessage(workbenchText.runsTimingRange, { start: startedText, end: finishedText })
      : startedText;
    timingText = durationLabel
      ? `${baseRange} · ${formatMessage(workbenchText.runsTimingDuration, { duration: durationLabel })}`
      : baseRange;
  }

  const botDisplayName = r.botName?.trim() || (r.botID ? r.botID : "");
  const showReportSection =
    Boolean(unifiedReportText) ||
    Boolean(!active && primaryReport) ||
    showSeparateExecutionSummary ||
    limitations.length > 0 ||
    insertedRows !== undefined ||
    (r.status === "succeeded" && !unifiedReportText && !showRawResultDetails && insertedRows === undefined);

  return (
    <AutomationWorkbenchLayout
      activeView="runs"
      mode="detail"
      headerTitle={title}
      headerBreadcrumb={<DetailBackBreadcrumb listLabel={runsText.runs} title={title} onBack={handleBack} />}
      headerActions={
        <div className="flex items-center gap-1.5">
          {isAdmin && (
            <DetailStepper
              index={currentIndex}
              loadedCount={groupItems.length}
              total={groupQuery.total}
              outOfList={outOfList}
              onPrev={() => stepToIndex(currentIndex - 1)}
              onNext={() => stepToIndex(currentIndex + 1)}
              onBackToList={handleBack}
            />
          )}
          {isRunning && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              loading={cancel.isPending}
              disabled={cancel.isPending}
              onClick={() => cancel.mutate()}
            >
              <Pause className="size-3.5" aria-hidden />
              <span>{workbenchText.runsStopRun}</span>
            </Button>
          )}
          {isQueued && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              loading={cancel.isPending}
              disabled={cancel.isPending}
              onClick={() => cancel.mutate()}
            >
              <span>{workbenchText.runsCancelQueued}</span>
            </Button>
          )}
          {canRerun && r.automationID && (
            <Button
              type="button"
              size="sm"
              loading={startRun.isPending}
              disabled={startRun.isPending}
              onClick={() =>
                startRun.mutate(r.automationID!, {
                  onSuccess: (nextRun) => {
                    void navigate({
                      to: "/runs/$runID",
                      params: { runID: nextRun.id },
                      search: listSearch,
                    });
                  },
                })
              }
            >
              <RotateCcw className="size-3.5" aria-hidden />
              <span>{workbenchText.runsRerun}</span>
            </Button>
          )}
        </div>
      }
      headerMore={[
        ...(r.automationID
          ? [
              {
                label: workbenchText.runsViewRule,
                icon: ExternalLink,
                link: { to: "/automations/$automationID" as const, params: { automationID: r.automationID } },
              },
              {
                label: eventsText.ruleAllEvents,
                icon: Activity,
                link: { to: "/events" as const, search: { automationID: r.automationID } },
              },
            ]
          : []),
        { label: runsText.delete, icon: Trash2, destructive: true, disabled: active, onClick: () => setDeleting(true) },
      ]}
      filterSections={rail}
    >
      <section aria-label={title} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <article
          data-run-layout="single-flow"
          data-run-detail-article=""
          className="mx-auto box-content flex max-w-(--doc-width) min-w-0 flex-col gap-[18px] px-6 pt-7 pb-12 sm:px-10"
        >
          <ConfirmDialog
            open={deleting}
            onOpenChange={setDeleting}
            title={formatMessage(runsText.deleteRunTitle, { title })}
            confirmLabel={runsText.deleteRun}
            description={runsText.deletesStepsNotificationRecordsDebug}
            onConfirm={async () => {
              await unwrap(client.DELETE("/api/v1/runs/{runID}", { params: { path: { runID } } }));
              toast.success(liveCopy(() => runsText.deleted));
              void queryClient.invalidateQueries({ queryKey: runKeys.all() });
              void navigate({ to: "/runs", search: listSearch, replace: true });
            }}
          />

          <div className="flex flex-col gap-1.5">
            <span
              data-run-status-label=""
              className={cn("inline-flex items-center gap-1.5 text-xs font-medium", statusMeta.colorClass)}
            >
              <span aria-hidden className="size-[7px] shrink-0 rounded-full bg-current" />
              <span>
                {statusMeta.label}
                {runningStepSuffix ? ` · ${runningStepSuffix}` : ""}
              </span>
            </span>
            <p
              title={title}
              className="m-0 line-clamp-2 text-[20px] font-semibold leading-[1.45] text-foreground"
            >
              {title}
            </p>
          </div>

          <section aria-label={runsText.originCard} className="-mt-1.5 grid min-w-0 gap-2">
            <dl className="m-0 grid grid-cols-[44px_minmax(0,1fr)] text-[12.5px]">
              <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                {workbenchText.runsOwnerLabel}
              </dt>
              <dd className="m-0 flex min-w-0 flex-wrap items-center gap-1.5 leading-[26px]">
                {r.botID ? (
                  <Link
                    to="/bots/$botID"
                    params={{ botID: r.botID }}
                    data-run-bot-badge={r.botID}
                    className="inline-flex items-center gap-1.5 font-medium text-foreground hover:text-primary hover:underline"
                  >
                    <BotAvatar
                      id={matchedBot?.id || r.botID}
                      avatar={matchedBot?.avatar}
                      name={botDisplayName}
                      disabled={matchedBot ? !matchedBot.enabled : false}
                      size="sm"
                    />
                    <span>{botDisplayName}</span>
                  </Link>
                ) : botDisplayName ? (
                  <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                    <BotAvatar name={botDisplayName} size="sm" />
                    <span>{botDisplayName}</span>
                  </span>
                ) : (
                  <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                    <span
                      aria-hidden="true"
                      className="inline-flex size-5 shrink-0 items-center justify-center rounded-[5px] bg-muted text-[10.5px] font-semibold text-sidebar-foreground"
                    >
                      {workbenchText.rulesStandaloneInitial}
                    </span>
                    <span>{workbenchText.rulesStandalone}</span>
                  </span>
                )}
                <span className="text-muted-foreground">
                  · {formatMessage(workbenchText.runsPermPrefix, { tier: permissionModeLabel(permissionTier) })}
                </span>
              </dd>

              <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                {workbenchText.runsTriggerLabel}
              </dt>
              <dd className="m-0 flex min-w-0 flex-col leading-[26px] text-sidebar-foreground">
                <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                  {sourceText && <span>{sourceText}</span>}
                  {triggerSessionLabel ? (
                    <span>
                      {sourceText ? "· " : ""}
                      {triggerSessionLabel}
                    </span>
                  ) : r.channelID ? (
                    <span className="inline-flex items-center gap-1">
                      {sourceText && <span aria-hidden>·</span>}
                      <SourceScope channelID={r.channelID} sessionIDs={r.sessionID ? [r.sessionID] : []} />
                    </span>
                  ) : null}
                  {continuesRunID && (
                    <Link
                      to="/runs/$runID"
                      params={{ runID: continuesRunID }}
                      data-run-parent-link={continuesRunID}
                      className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline"
                    >
                      <span>{sourceText || triggerSessionLabel || r.channelID ? "· " : ""}{workbenchText.runsContinuesPrevious}</span>
                      <ChevronRight className="size-3.5" aria-hidden />
                    </Link>
                  )}
                  {(r.eventID || (typeof (r.config as { eventID?: unknown } | undefined)?.eventID === "string" ? (r.config as { eventID: string }).eventID : "")) && (
                    <Link
                      to="/events"
                      search={{
                        eventID:
                          r.eventID ||
                          (r.config as { eventID: string }).eventID,
                      }}
                      data-run-event-link={r.eventID || (r.config as { eventID: string }).eventID}
                      className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline"
                    >
                      <span>
                        {sourceText || triggerSessionLabel || r.channelID || continuesRunID ? "· " : ""}
                        {eventsText.triggeringEvent}
                      </span>
                      <ChevronRight className="size-3.5" aria-hidden />
                    </Link>
                  )}
                </div>
                {continuationPrompt && (
                  <div
                    data-run-continuation-prompt=""
                    className="mt-1 rounded-md border border-border-subtle bg-background/70 px-2.5 py-2 text-xs leading-relaxed text-foreground"
                  >
                    <div className="mb-0.5 text-[11px] font-medium text-muted-foreground">
                      {workbenchText.runsContinuationPromptLabel}
                    </div>
                    <div className="whitespace-pre-wrap break-words">
                      {formatPromptPlainText(continuationPrompt)}
                    </div>
                  </div>
                )}
                {(origin?.senderName || origin?.messageSnippet) && (
                  <span className="truncate text-xs text-muted-foreground">
                    {origin.senderName}
                    {origin.senderName && origin.messageSnippet ? " · " : ""}
                    {origin.messageSnippet}
                  </span>
                )}
              </dd>

              <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                {workbenchText.runsTimeLabel}
              </dt>
              <dd
                data-run-timing=""
                className="m-0 flex min-w-0 flex-wrap items-center leading-[26px] text-sidebar-foreground tabular"
              >
                {timingText}
              </dd>
            </dl>

            <ArtifactsStrip artifacts={artifacts} />
          </section>

          {isRunning && r.totalSteps > 0 && (
            <div data-run-progress="" className="flex items-center gap-2.5">
              <span className="h-1.5 flex-1 overflow-hidden rounded-pill bg-border-subtle">
                <span
                  className="block h-full rounded-pill bg-primary transition-all"
                  style={{ width: `${progressPct}%` }}
                />
              </span>
              <span className="text-xs text-sidebar-foreground tabular whitespace-nowrap">
                {formatMessage(workbenchText.runsProgressSteps, { completed: r.completedSteps, total: r.totalSteps })}
              </span>
            </div>
          )}

          {r.error && (
            <div
              role="alert"
              data-run-error-block=""
              className="flex flex-col gap-1 rounded-lg bg-destructive-soft px-3.5 py-2.5"
            >
              <span className="text-[12.5px] font-semibold text-destructive">
                {r.status === "partial" ? workbenchText.runsPartialErrorTitle : workbenchText.runsFailedErrorTitle}
              </span>
              <code className="font-mono text-[11.5px] leading-[1.6] text-destructive whitespace-pre-wrap wrap-anywhere">
                {r.error}
              </code>
            </div>
          )}

          {!active && gaps.length > 0 && (
            <section
              aria-label={formatMessage(runsText.gapsTitle, { count: gaps.length })}
              data-run-gaps=""
              className="grid min-w-0 gap-2 border-l-2 border-warning bg-warning-soft/35 px-3.5 py-2.5 text-xs"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 font-medium text-warning">
                  <AlertTriangle aria-hidden className="size-3.5 shrink-0" />
                  <span>{formatMessage(runsText.gapsTitle, { count: gaps.length })}</span>
                </div>
                {canContinue && (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={continueRun.isPending}
                    onClick={() => submitContinuation(buildRetryGapsPrompt(gaps), false)}
                    className="h-7 gap-1.5 px-2.5 text-xs whitespace-nowrap"
                  >
                    <RotateCcw aria-hidden className="size-3.5" />
                    {continueRun.isPending ? runsText.retryingFailedGaps : runsText.retryFailedGaps}
                  </Button>
                )}
              </div>
              <ul className="grid gap-1 text-muted-foreground">
                {gaps.map((gap, index) => (
                  <li key={`${gap.start}:${gap.end}:${index}`} className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 wrap-anywhere">
                    <span className="text-xs text-foreground/85 tabular">
                      {formatDateTime(gap.start, true)} → {formatDateTime(gap.end, true)}
                    </span>
                    <span className="text-destructive">{gap.error}</span>
                  </li>
                ))}
              </ul>
            </section>
          )}

          {showReportSection && (
            <section data-run-primary-column="" className="flex min-w-0 flex-col gap-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-baseline gap-2">
                  <h2 className="m-0 text-xs font-semibold text-foreground">{runsText.reportText}</h2>
                  {insertedRows !== undefined && (
                    <span className="text-xs text-muted-foreground tabular">
                      {formatMessage(workbenchText.runsInsertedRowsNote, { count: insertedRows })}
                    </span>
                  )}
                </div>
                {primaryReport && (
                  <Link
                    to="/library"
                    search={artifactLibrarySearch(primaryReport) as never}
                    className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline"
                  >
                    <span>{runsText.openInLibrary}</span>
                    <ChevronRight aria-hidden className="size-3.5" />
                  </Link>
                )}
              </div>

              {unifiedReportText ? (
                <div className="min-w-0">
                  <ReportMarkdown
                    text={unifiedReportText}
                    variant="document"
                    libraryLinks={primaryReport?.links}
                    refs={primaryReport?.refs}
                    resolveLibraryPaths
                    resolveMissingRefs={!trace.isPending}
                  />
                </div>
              ) : !active && !showRawResultDetails && insertedRows === undefined && limitations.length === 0 ? (
                <EmptyState title={runsText.noReportText} className="py-6" />
              ) : null}

              {showSeparateExecutionSummary && (
                <div className="grid min-w-0 gap-1.5 border-l-2 border-border py-0.5 pl-3.5">
                  <h3 className="m-0 text-xs font-semibold text-muted-foreground">{runsText.executionSummary}</h3>
                  <div className="min-w-0 text-xs text-muted-foreground">
                    <ReportMarkdown
                      text={executionReplyText}
                      variant="prose"
                      className="prose-morning text-xs"
                      refs={primaryReport?.refs}
                      resolveLibraryPaths
                      resolveMissingRefs={!trace.isPending}
                      fallbackClassName="text-xs"
                    />
                  </div>
                </div>
              )}

              {limitations.length > 0 && (
                <div className="border-l-2 border-warning pl-3 text-sm">
                  <div className="mb-1 text-xs font-medium text-warning">{runsText.limitations}</div>
                  <ul className="list-disc space-y-1 pl-4 text-muted-foreground">
                    {limitations.map((line, index) => (
                      <li key={index}>{line}</li>
                    ))}
                  </ul>
                </div>
              )}
            </section>
          )}

          {trace.isPending ? (
            <section className="grid min-w-0 gap-2">
              <Skeleton className="h-8 w-64" />
            </section>
          ) : trace.error ? (
            <section className="grid min-w-0 gap-2">
              <LoadError resource="run" error={trace.error} onRetry={() => trace.refetch()} />
            </section>
          ) : timeline.length > 0 ? (
            <section className="flex min-w-0 flex-col gap-2">
              <h2 className="m-0 text-xs font-semibold text-foreground">{runsText.steps}</h2>
              <RunTraceSection
                nodes={timeline}
                defaultExpanded={defaultExpandProcess}
                runStatus={r.status}
                runDuration={durationLabel}
                liveNow={liveNow}
              />
            </section>
          ) : (r.steps?.length ?? 0) > 0 ? (
            <StepsTimeline run={r} title={title} />
          ) : active ? (
            <section className="flex min-w-0 flex-col gap-2">
              <h2 className="m-0 text-xs font-semibold text-foreground">{runsText.steps}</h2>
              <RunTraceSection
                nodes={[]}
                defaultExpanded
                runStatus={r.status}
                runDuration={durationLabel}
                liveNow={liveNow}
              />
            </section>
          ) : null}

          {!!r.producedAttention?.length && (
            <section
              aria-label={runsText.producedAttention}
              data-run-produced-attention=""
              className="flex flex-col gap-2"
            >
              <h2 className="m-0 text-xs font-semibold text-foreground">{workbenchText.runsOutputsHeading}</h2>
              <ul className="m-0 flex list-none flex-col gap-1.5 p-0">
                {r.producedAttention.map((item) => {
                  const isAttentionBucket =
                    item.bucket === "attention" ||
                    (item.kind === "outbox" ? item.status !== "draft" : item.status === "uncertain");
                  const prefix =
                    item.kind === "outbox"
                      ? isAttentionBucket
                        ? runsText.outboxAttentionRequired
                        : runsText.draftAwaitingConfirmation
                      : isAttentionBucket
                        ? runsText.actionAttentionRequired
                        : runsText.actionAwaitingApproval;
                  const displayTitle = item.title ? (holdReasonLabels[item.title] ?? item.title) : "";
                  const label = `${prefix}${displayTitle ? ` · ${displayTitle}` : ""}`;
                  const OutputIcon = isAttentionBucket
                    ? AlertTriangle
                    : item.kind === "outbox"
                      ? Send
                      : ShieldAlert;
                  const outputIconClass = isAttentionBucket
                    ? "size-3.5 shrink-0 text-destructive"
                    : item.kind === "outbox"
                      ? "size-3.5 shrink-0"
                      : "size-3.5 shrink-0 text-warning";
                  return (
                    <li key={`${item.kind}:${item.id}`}>
                      {item.kind === "outbox" ? (
                        <Link
                          to="/outbox/$outboxID"
                          params={{ outboxID: item.id }}
                          data-run-attention-link={`${item.kind}:${item.id}`}
                          className="inline-flex max-w-full min-w-0 items-center gap-1.5 text-[12.5px] text-primary hover:underline"
                        >
                          <OutputIcon aria-hidden className={outputIconClass} />
                          <span className="truncate">{label}</span>
                          <ChevronRight aria-hidden className="size-3.5 shrink-0" />
                        </Link>
                      ) : (
                        <Link
                          to="/attention/$itemID"
                          params={{ itemID: item.id }}
                          data-run-attention-link={`${item.kind}:${item.id}`}
                          className="inline-flex max-w-full min-w-0 items-center gap-1.5 text-[12.5px] text-primary hover:underline"
                        >
                          <OutputIcon aria-hidden className={outputIconClass} />
                          <span className="truncate">{label}</span>
                          <ChevronRight aria-hidden className="size-3.5 shrink-0" />
                        </Link>
                      )}
                    </li>
                  );
                })}
              </ul>
            </section>
          )}

          {showRawResultDetails && (
            <details data-run-raw-result="" className="min-w-0 border-t border-border-subtle pt-3">
              <summary className="w-fit cursor-pointer text-xs font-medium text-muted-foreground hover:text-foreground">
                {workbenchText.runsRawResult}
              </summary>
              <div className="mt-2">
                <Code className="border-0 bg-muted">
                  {typeof r.result === "string" && r.result !== "" ? r.result : resultJSON}
                </Code>
              </div>
            </details>
          )}

          {canContinue && (
            <form
              data-run-continue-form=""
              onSubmit={(event) => {
                event.preventDefault();
                submitContinuation(followUpPrompt, true);
              }}
              className="grid min-w-0 gap-2 border-t border-border-subtle pt-4"
            >
              <label htmlFor="run-continue-input" className="text-xs font-medium text-muted-foreground">
                {runsText.continueRunLabel}
              </label>
              <div className="flex items-center gap-2">
                <Input
                  id="run-continue-input"
                  value={followUpPrompt}
                  onChange={(event) => {
                    setFollowUpPrompt(event.target.value);
                    if (continueError) setContinueError("");
                  }}
                  placeholder={runsText.continueRunPlaceholder}
                  disabled={continueRun.isPending}
                  className="min-w-0 flex-1"
                />
                <Button
                  type="submit"
                  size="sm"
                  disabled={continueRun.isPending || !followUpPrompt.trim()}
                  className="shrink-0 whitespace-nowrap"
                >
                  {continueRun.isPending ? runsText.continueRunStarting : runsText.continueRunSubmit}
                </Button>
              </div>
              {continueError && (
                <div role="alert" className="rounded-control bg-destructive-soft px-3 py-1.5 text-xs text-destructive wrap-anywhere">
                  {continueError}
                </div>
              )}
            </form>
          )}
        </article>
      </section>
    </AutomationWorkbenchLayout>
  );
}
