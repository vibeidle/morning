import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  AlertCircle,
  AlertTriangle,
  Bot,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Copy,
  GitMerge,
  Loader2,
  Puzzle,
  ScanSearch,
  Send,
  Webhook as WebhookIcon,
  X,
  Zap,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import {
  client,
  errorMessage,
  unwrap,
  type Channel,
  type EventDetail,
  type EventDetailWebhookCall,
  type EventDiagnoseResp,
  type EventExecutionDetail,
  type Webhook,
} from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import { channelLabel } from "@/lib/channels";
import { eventVisualKind } from "@/lib/event-policy";
import { parseWithFieldSource } from "@/lib/source-json";
import { cn, prettyJSON } from "@/lib/utils";
import { webhookName, webhooksKey } from "@/lib/webhooks";
import { eventsText, eventTranslatedName } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import {
  EventIcon,
  formatDropSpan,
  formatHms,
  formatHmsMs,
  formatMd,
  formatMdHm,
  formatMsDuration,
} from "./event-visual";

const FAILED_EXEC_STATUSES = new Set([
  "failed",
  "run_failed",
  "not_admitted",
  "rejected",
  "error",
  "partial",
  "interrupted",
  "evicted",
]);

function localizeDiagnosticDetail(detail: string | undefined, needsContentCheck: boolean): string {
  if (!detail) {
    return needsContentCheck ? eventsText.diagNeedsContentDetailGeneric : "";
  }
  if (detail === "Session type is not cached; cannot confirm direct chat.") {
    return eventsText.diagDirectUnresolvedDetail;
  }
  if (needsContentCheck) {
    const match = /content conditions \((.+)\) require reading the original message\./.exec(detail);
    if (match) {
      const zh = eventsText.diagMatched === "命中";
      const localizedSummary = match[1]
        .replace(/\bcontains:/g, zh ? "包含:" : "Keywords:")
        .replace(/\bprefixes:/g, zh ? "前缀:" : "Starts with:")
        .replace(/\bignorePrefixes:/g, zh ? "排除:" : "Ignore:")
        .replace(/;\s*/g, zh ? "；" : "; ");
      return formatMessage(eventsText.diagNeedsContentDetail, { summary: localizedSummary });
    }
    return eventsText.diagNeedsContentDetailGeneric;
  }
  return detail;
}

function diagnosticSortRank(item: { matched: boolean; needsContentCheck?: boolean }): number {
  if (item.needsContentCheck) return 1;
  if (item.matched) return 0;
  return 2;
}

function diagnosticReasonLabel(reason: string, matched: boolean): string {
  if (matched) return eventsText.diagMatched;
  switch (reason) {
    case "disabled":
    case "rule_disabled":
    case "paused":
      return eventsText.diagDisabled;
    case "bot_disabled":
      return eventsText.diagBotDisabled;
    case "session_mismatch":
    case "session_not_matched":
    case "session_out_of_scope":
      return eventsText.diagSessionMismatch;
    case "channel_mismatch":
      return eventsText.diagChannelMismatch;
    case "sender_denied":
    case "sender_blocked":
      return eventsText.diagSenderDenied;
    case "sender_not_allowed":
    case "sender_mismatch":
      return eventsText.diagSenderNotAllowed;
    case "sender_unresolved":
      return eventsText.diagSenderUnresolved;
    case "filter_mismatch":
      return eventsText.diagFilterMismatch;
    case "source_permission":
      return eventsText.diagSourcePermission;
    case "plugin_skipped":
      return eventsText.diagPluginSkipped;
    case "plugin_missing":
      return eventsText.diagPluginMissing;
    case "invalid_rules":
    case "invalid_matching_rules":
    case "invalid_event_scope":
      return eventsText.diagInvalidRules;
    case "source_unreadable":
      return eventsText.diagSourceUnreadable;
    case "automation_busy":
      return eventsText.diagAutomationBusy;
    case "automation_unavailable":
      return eventsText.diagAutomationUnavailable;
    case "retry_exhausted":
      return eventsText.diagRetryExhausted;
    case "target_missing":
      return eventsText.diagTargetMissing;
    case "unknown_outcome":
      return eventsText.diagUnknownOutcome;
    case "canceled":
      return eventsText.diagCanceled;
    case "mention_required":
    case "mention_self_required":
    case "not_mentioned":
    case "missing_mention_self":
      return eventsText.diagNotMentioned;
    case "self_message":
    case "is_self":
      return eventsText.diagSelfMessage;
    case "event_mismatch":
    case "event_type_mismatch":
      return eventsText.diagEventMismatch;
    case "trigger_mismatch":
      return eventsText.diagTriggerMismatch;
    case "cooldown":
    case "debounced":
      return eventsText.diagCooldown;
    default:
      return reason;
  }
}

function executionStatusIcon(status: string) {
  switch (status) {
    case "succeeded":
    case "ok":
    case "done":
      return <CheckCircle2 className="size-[15px] shrink-0 text-success" aria-hidden />;
    case "failed":
    case "run_failed":
    case "not_admitted":
    case "rejected":
    case "error":
    case "partial":
    case "interrupted":
    case "evicted":
      return <AlertCircle className="size-[15px] shrink-0 text-destructive" aria-hidden />;
    case "running":
    case "claimed":
    case "queued":
    case "pending":
    case "assigned":
    case "retrying":
    case "deferred":
      return <Loader2 className="size-[15px] shrink-0 animate-spin text-running" aria-hidden />;
    default:
      return <GitMerge className="size-[15px] shrink-0 text-muted-foreground" aria-hidden />;
  }
}

function formatExactJSON(value: unknown): string {
  if (typeof value === "string") {
    try {
      return JSON.stringify(parseWithFieldSource(value, []), null, 2);
    } catch {
      return value;
    }
  }
  return prettyJSON(value);
}

function executionDurationMs(exec: EventExecutionDetail): number | undefined {
  const run = exec.runs?.[0];
  if (run?.createdAt && run.finishedAt) {
    const diff = Date.parse(run.finishedAt) - Date.parse(run.createdAt);
    if (Number.isFinite(diff) && diff >= 0) return diff;
  }
  const lastAttempt = exec.attempts[exec.attempts.length - 1];
  if (lastAttempt?.startedAt && lastAttempt.finishedAt) {
    const diff = Date.parse(lastAttempt.finishedAt) - Date.parse(lastAttempt.startedAt);
    if (Number.isFinite(diff) && diff >= 0) return diff;
  }
  return undefined;
}

function callRequestPreview(call: EventDetailWebhookCall): string {
  const ts = Math.floor(Date.parse(call.startedAt) / 1000) || 0;
  const headers = `webhook-id: ${call.eventID}\nwebhook-timestamp: ${ts}`;
  if (call.event === undefined || call.event === null) return headers;
  return `${headers}\n\n${formatExactJSON(call.event)}`;
}

export interface EventDrawerProps {
  eventID: string;
  channelsByID: ReadonlyMap<string, Channel>;
  sessionNameOf: (channelID?: string, sessionID?: string) => string;
  hasPrev: boolean;
  hasNext: boolean;
  onStep: (delta: -1 | 1) => void;
  onClose: () => void;
  onFilterChannel?: (channelID: string) => void;
}

export function EventDrawer({
  eventID,
  channelsByID,
  sessionNameOf,
  hasPrev,
  hasNext,
  onStep,
  onClose,
  onFilterChannel,
}: EventDrawerProps) {
  useLocale();
  const queryClient = useQueryClient();
  const [showData, setShowData] = useState<boolean | null>(null);
  const [openCallID, setOpenCallID] = useState("");
  const [confirmCallID, setConfirmCallID] = useState("");
  const [diagnostics, setDiagnostics] = useState<EventDiagnoseResp | null>(null);

  const activeEventIDRef = useRef(eventID);
  activeEventIDRef.current = eventID;
  const diagnoseSeqRef = useRef(0);
  const pendingPollStartedAtRef = useRef<number>(Date.now());

  useEffect(() => {
    setShowData(null);
    setOpenCallID("");
    setConfirmCallID("");
    setDiagnostics(null);
    diagnoseSeqRef.current += 1;
    pendingPollStartedAtRef.current = Date.now();
  }, [eventID]);

  const detailQuery = useQuery({
    queryKey: ["event-detail", eventID],
    queryFn: () =>
      unwrap<EventDetail>(
        client.GET("/api/v1/events/log/{eventID}", {
          parseAs: "text",
          params: { path: { eventID } },
        }),
        (source) => parseWithFieldSource(source, []),
      ),
    structuralSharing: false,
    refetchInterval: (query) => {
      const data = query.state.data;
      if (data?.evaluation === "pending" && Date.now() - pendingPollStartedAtRef.current < 10_000) {
        return 1000;
      }
      return false;
    },
  });

  const webhooksQuery = useQuery({
    queryKey: webhooksKey,
    queryFn: async () => (await unwrap<{ items: Webhook[] }>(client.GET("/api/v1/webhooks"))).items ?? [],
    staleTime: 30_000,
  });
  const webhooksByID = new Map((webhooksQuery.data ?? []).map((w) => [w.id, w] as const));

  const diagnoseMutation = useMutation({
    mutationFn: async ({ reqEventID, seq }: { reqEventID: string; seq: number }) => {
      const res = await unwrap<EventDiagnoseResp>(
        client.POST("/api/v1/events/log/{eventID}/diagnose", {
          params: { path: { eventID: reqEventID } },
        }),
      );
      return { res, reqEventID, seq };
    },
    onSuccess: ({ res, reqEventID, seq }) => {
      if (activeEventIDRef.current !== reqEventID || diagnoseSeqRef.current !== seq) return;
      if (res.eventID && res.eventID !== reqEventID) return;
      setDiagnostics(res);
    },
    onError: (err, vars) => {
      if (activeEventIDRef.current !== vars.reqEventID || diagnoseSeqRef.current !== vars.seq) return;
      toast.error(errorMessage(err));
    },
  });

  const redeliverMutation = useMutation({
    mutationFn: ({ webhookID, callID }: { webhookID: string; callID: string }) =>
      unwrap(
        client.POST("/api/v1/webhooks/{webhookID}/calls/{callID}/redeliver", {
          params: { path: { webhookID, callID } },
        }),
      ),
    onSuccess: () => {
      setConfirmCallID("");
      toast.success(eventsText.redeliverSent);
      void queryClient.invalidateQueries({ queryKey: ["event-detail", eventID] });
      void queryClient.invalidateQueries({ queryKey: ["events-log"] });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const copyValue = (text: string) => {
    void copyTextToClipboard(text)
      .then(() => toast.success(shared.copied))
      .catch(() => toast.error(shared.copyFailed));
  };

  const detail = detailQuery.data;
  const eventType = detail?.type || "";
  const translated = eventType ? eventTranslatedName(eventType) : "";
  const channel = detail?.channelID ? channelsByID.get(detail.channelID) : undefined;
  const chName = channel ? channelLabel(channel) : detail?.channelID || "";
  const resolvedSession =
    detail?.sessionName ||
    (detail?.sessionID ? sessionNameOf(detail.channelID, detail.sessionID) : "");
  const headingSession = resolvedSession || chName;
  const senderDisplay = detail?.senderName || detail?.senderID || "";
  const originMeta = [
    senderDisplay && senderDisplay !== headingSession ? senderDisplay : "",
    resolvedSession && chName ? chName : "",
  ]
    .filter(Boolean)
    .join(" · ");

  const isDurable =
    detail?.evaluation === "recorded" ||
    detail?.evaluation === "not_recorded" ||
    detail?.evaluation === "pending";
  const isInternalWebhookTest =
    !detail?.channelID &&
    (detail?.sourceResource?.kind === "webhook" || detail?.sourceResource?.kind === "webhook_test");
  const isMessage = eventType === "message.created";
  const hasPayload = Boolean(detail?.data) && !isMessage && !isInternalWebhookTest;
  const dataExpanded = showData ?? !detail?.sourceResource;

  const execs = detail?.executions ?? [];
  const calls = detail?.webhookCalls ?? [];
  const drops = detail?.possibleWebhookDrops ?? [];

  const autoHasBad = execs.some((x) => FAILED_EXEC_STATUSES.has(x.status));
  const autoHasOk = execs.some((x) => x.status === "succeeded" || x.status === "ok" || x.status === "done");

  const latestCallsByHook = new Map<string, EventDetailWebhookCall>();
  for (const c of calls) {
    const prev = latestCallsByHook.get(c.webhookID);
    if (!prev || c.attemptNo > prev.attemptNo) latestCallsByHook.set(c.webhookID, c);
  }
  const latestCalls = [...latestCallsByHook.values()];
  const hookHasBad = latestCalls.some((c) => c.status === "failed" && c.statusCode > 0);
  const hookHasWarn =
    latestCalls.some((c) => c.status === "failed" && c.statusCode === 0) || drops.length > 0;
  const hookHasOk = latestCalls.some((c) => c.status === "succeeded");

  const kindColorClass =
    eventType
      ? {
          message: "text-event-message",
          people: "text-event-people",
          channel: "text-event-channel",
          run: "text-event-run",
          outbox: "text-event-outbox",
          bot: "text-event-bot",
          custom: "text-event-custom",
        }[eventVisualKind(eventType)]
      : "text-muted-foreground";

  return (
    <aside
      aria-label={eventsText.drawerAria}
      data-event-drawer={eventID}
      className="absolute inset-y-0 right-0 z-20 flex w-[600px] max-w-full flex-col border-l border-border bg-background shadow-peek"
    >
      <header className="flex h-11 shrink-0 items-center gap-2 border-b border-border-subtle pr-3 pl-5">
        {eventType && <EventIcon type={eventType} size={16} />}
        {translated && (
          <h2 className="text-sm font-semibold whitespace-nowrap text-foreground">{translated}</h2>
        )}
        <span
          className={cn(
            "min-w-0 truncate font-mono text-xs",
            translated ? "text-muted-foreground" : "font-medium text-foreground",
          )}
        >
          {eventType || eventID}
        </span>
        {eventType && (
          <button
            type="button"
            aria-label={eventsText.copyEventName}
            title={shared.copy}
            onClick={() => copyValue(eventType)}
            className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
          >
            <Copy className="size-3" aria-hidden />
          </button>
        )}
        <span className="flex-1" />
        <button
          type="button"
          disabled={!hasPrev}
          aria-label={eventsText.prevEvent}
          title={eventsText.prevEvent}
          onClick={() => onStep(-1)}
          className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
        >
          <ChevronUp className="size-3.5" aria-hidden />
        </button>
        <button
          type="button"
          disabled={!hasNext}
          aria-label={eventsText.nextEvent}
          title={eventsText.nextEvent}
          onClick={() => onStep(1)}
          className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
        >
          <ChevronDown className="size-3.5" aria-hidden />
        </button>
        <button
          type="button"
          aria-label={eventsText.closeDrawer}
          title={eventsText.closeDrawer}
          onClick={onClose}
          className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
        >
          <X className="size-4" aria-hidden />
        </button>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto p-5">
        {detailQuery.isPending ? (
          <div className="grid gap-4">
            <Skeleton className="h-24" />
            <Skeleton className="h-28" />
            <Skeleton className="h-24" />
          </div>
        ) : detailQuery.error ? (
          <LoadError resource="event" error={detailQuery.error} onRetry={() => void detailQuery.refetch()} />
        ) : detail ? (
          <div>
            <section className="relative grid grid-cols-[28px_minmax(0,1fr)] gap-x-3 pb-7 before:absolute before:top-8 before:bottom-1 before:left-[13.5px] before:w-px before:bg-border">
              <span className={cn("flex size-7 items-center justify-center rounded-full bg-muted", kindColorClass)}>
                {eventType ? <EventIcon type={eventType} size={14} /> : <Zap className="size-3.5" aria-hidden />}
              </span>
              <div className="min-w-0">
                <div className="mb-2 flex min-h-7 items-center gap-2">
                  <h2 className="flex-1 text-[13px] font-semibold text-foreground">{eventsText.sectionSource}</h2>
                  {isMessage && isDurable && detail.channelID && detail.sessionID && detail.messageID && (
                    <Link
                      to="/chat/$channelID/$sessionID"
                      params={{ channelID: detail.channelID, sessionID: detail.sessionID }}
                      search={{ message: detail.messageID }}
                      className="inline-flex h-7 items-center rounded-control px-2.5 text-[12.5px] font-medium text-foreground transition-colors hover:bg-hover"
                    >
                      {eventsText.viewOriginalMessage}
                    </Link>
                  )}
                </div>

                {headingSession && (
                  <div className="mb-2.5">
                    {!resolvedSession && !originMeta && !detail.isMentionSelf ? (
                      <p className="flex items-center gap-1.5 text-sm leading-snug font-medium text-foreground">
                        {channel && <ChannelIcon type={channel.type} icon={channel.icon} size={14} tone="tinted" />}
                        <span className="min-w-0 truncate">{headingSession}</span>
                      </p>
                    ) : (
                      <>
                        <p className="text-sm leading-snug font-medium text-foreground wrap-anywhere">
                          {headingSession}
                        </p>
                        {(originMeta || detail.isMentionSelf || channel) && (
                          <p className="mt-0.5 flex items-center gap-1.5 text-[12.5px] text-muted-foreground">
                            {channel && <ChannelIcon type={channel.type} icon={channel.icon} size={14} tone="tinted" />}
                            {originMeta && <span className="truncate">{originMeta}</span>}
                            {detail.isMentionSelf && (
                              <span className="inline-flex h-5 shrink-0 items-center rounded-pill bg-muted px-2 text-[11.5px] font-medium text-muted-foreground shadow-[inset_0_0_0_1px_var(--border)]">
                                {eventsText.mentionSelf}
                              </span>
                            )}
                          </p>
                        )}
                      </>
                    )}
                  </div>
                )}

                {detail.evaluation === "non_durable" && detail.sourceResource && (
                  <SourceResourceCard
                    kind={detail.sourceResource.kind}
                    id={detail.sourceResource.id}
                    eventType={eventType}
                    channelsByID={channelsByID}
                    webhooksByID={webhooksByID}
                    onFilterChannel={onFilterChannel}
                  />
                )}

                <dl className="grid grid-cols-[64px_minmax(0,1fr)] items-center gap-x-3 gap-y-1 text-[12.5px]">
                  <dt className="text-muted-foreground">{eventsText.fieldTime}</dt>
                  <dd className="min-h-6 flex items-center text-foreground tabular">
                    {detail.time ? `${formatMd(detail.time)} ${formatHmsMs(detail.time)}` : "—"}
                  </dd>
                  <dt className="text-muted-foreground">{eventsText.fieldEventID}</dt>
                  <dd className="flex min-h-6 min-w-0 items-center gap-1">
                    <span className="min-w-0 truncate font-mono text-xs text-foreground">{detail.eventID}</span>
                    <button
                      type="button"
                      aria-label={eventsText.copyEventID}
                      title={shared.copy}
                      onClick={() => copyValue(detail.eventID)}
                      className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                    >
                      <Copy className="size-3" aria-hidden />
                    </button>
                  </dd>
                </dl>

                {detail.evaluation === "pruned" && detail.coverageFrom && (
                  <div className="flex items-center gap-3 pt-3.5 text-[11.5px] text-muted-foreground before:h-px before:flex-1 before:bg-border-subtle after:h-px after:flex-1 after:bg-border-subtle">
                    {formatMessage(eventsText.prunedNotice, { time: formatMdHm(detail.coverageFrom) })}
                  </div>
                )}

                {hasPayload && (
                  <div className="mt-1.5">
                    <button
                      type="button"
                      aria-expanded={dataExpanded}
                      onClick={() => setShowData(!dataExpanded)}
                      className="inline-flex h-7 items-center gap-1 text-[12.5px] font-medium text-foreground hover:underline"
                    >
                      {dataExpanded ? (
                        <ChevronDown className="size-3.5 text-muted-foreground" aria-hidden />
                      ) : (
                        <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />
                      )}
                      {eventsText.payloadToggle}
                    </button>
                    {dataExpanded && (
                      <pre className="mt-1 max-h-60 overflow-auto rounded-control bg-muted px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap text-foreground wrap-anywhere">
                        {formatExactJSON(detail.data)}
                      </pre>
                    )}
                  </div>
                )}
              </div>
            </section>

            {isDurable && (
              <section className="relative grid grid-cols-[28px_minmax(0,1fr)] gap-x-3 pb-7 before:absolute before:top-8 before:bottom-1 before:left-[13.5px] before:w-px before:bg-border">
                <span
                  className={cn(
                    "flex size-7 items-center justify-center rounded-full",
                    autoHasBad
                      ? "bg-destructive-soft text-destructive"
                      : autoHasOk
                        ? "bg-success-soft text-success"
                        : "bg-muted text-muted-foreground",
                  )}
                >
                  <Zap className="size-3.5" aria-hidden />
                </span>
                <div className="min-w-0">
                  <div className="mb-2 flex min-h-7 items-center gap-2">
                    <h2 className="flex-1 text-[13px] font-semibold text-foreground">
                      {eventsText.sectionAutomation}
                    </h2>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={diagnoseMutation.isPending}
                      onClick={() => {
                        const seq = ++diagnoseSeqRef.current;
                        diagnoseMutation.mutate({ reqEventID: eventID, seq });
                      }}
                    >
                      {diagnoseMutation.isPending ? (
                        <Loader2 className="size-3.5 animate-spin" aria-hidden />
                      ) : (
                        <ScanSearch className="size-3.5" aria-hidden />
                      )}
                      {eventsText.checkWithCurrentRules}
                    </Button>
                  </div>

                  {execs.length > 0 ? (
                    <div className="divide-y divide-border-subtle rounded-card bg-card shadow-[inset_0_0_0_1px_var(--border)]">
                      {execs.map((exec) => {
                        const isCoalesced = exec.status === "coalesced";
                        const targetRunID = isCoalesced
                          ? exec.finalRunID
                          : exec.runs?.[0]?.runID || exec.attempts.findLast((a) => a.runID)?.runID;
                        const durMs = executionDurationMs(exec);
                        const primaryRun = exec.runs?.[0];
                        const isRunning =
                          exec.status === "running" ||
                          exec.status === "claimed" ||
                          exec.status === "queued" ||
                          exec.status === "pending" ||
                          exec.status === "assigned";
                        const isRetrying = exec.status === "retrying";
                        const isDeferred = exec.status === "deferred";
                        const isFailed = FAILED_EXEC_STATUSES.has(exec.status);

                        return (
                          <div key={`${exec.automationID}:${exec.sequence}`}>
                            <div className="flex min-h-10 items-center gap-2 px-3 text-[13px]">
                              {executionStatusIcon(exec.status)}
                              <span className="min-w-0 flex-1 truncate font-medium text-foreground">
                                {exec.automationName || exec.automationID}
                              </span>
                              {primaryRun && (primaryRun.outboxTotal ?? 0) > 0 && (
                                <span className="shrink-0 text-xs text-muted-foreground tabular whitespace-nowrap">
                                  {formatMessage(eventsText.outboxCountSummary, {
                                    done: primaryRun.outboxDone ?? 0,
                                    total: primaryRun.outboxTotal ?? 0,
                                  })}
                                  {(primaryRun.outboxFailed ?? 0) > 0 && (
                                    <span className="ml-1 text-destructive">
                                      ·{" "}
                                      {formatMessage(eventsText.outboxFailedSummary, {
                                        failed: primaryRun.outboxFailed ?? 0,
                                      })}
                                    </span>
                                  )}
                                </span>
                              )}
                              <span className="shrink-0 text-xs text-muted-foreground tabular whitespace-nowrap">
                                {isCoalesced
                                  ? eventsText.coalescedArrow
                                  : isRetrying
                                    ? eventsText.dotRetrying
                                    : isDeferred
                                      ? eventsText.dotDeferred
                                      : isRunning
                                        ? eventsText.dotRun
                                        : formatMsDuration(durMs)}
                              </span>
                              {targetRunID ? (
                                <Link
                                  to="/runs/$runID"
                                  params={{ runID: targetRunID }}
                                  className="inline-flex shrink-0 items-center gap-0.5 text-[12.5px] font-medium text-foreground whitespace-nowrap hover:underline"
                                >
                                  {isCoalesced && exec.finalRunAt
                                    ? formatMessage(eventsText.coalescedRunLink, {
                                        time: formatHms(exec.finalRunAt),
                                      })
                                    : eventsText.viewRun}
                                  <ChevronRight className="size-3" aria-hidden />
                                </Link>
                              ) : null}
                            </div>
                            {exec.reason && (isFailed || isRetrying || exec.status === "canceled") && (
                              <p
                                className={cn(
                                  "-mt-1 px-3 pb-2.5 pl-9 text-xs leading-normal wrap-anywhere",
                                  isFailed ? "text-destructive" : "text-muted-foreground",
                                )}
                              >
                                {diagnosticReasonLabel(exec.reason, false)}
                              </p>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  ) : (
                    <p className="text-[13px] text-muted-foreground">
                      {detail.evaluation === "pending"
                        ? eventsText.evaluationPending
                        : eventsText.noRulesTriggered}
                    </p>
                  )}

                  {diagnostics && (!diagnostics.eventID || diagnostics.eventID === eventID) && (
                    <div className="mt-3" data-event-diagnostics="">
                      <div className="flex h-7 items-center">
                        <h3 className="flex-1 text-xs font-medium text-muted-foreground">
                          {eventsText.checkedAgainstCurrentRules}
                        </h3>
                        <button
                          type="button"
                          aria-label={eventsText.collapseDiagnostics}
                          onClick={() => setDiagnostics(null)}
                          className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                        >
                          <X className="size-3" aria-hidden />
                        </button>
                      </div>
                      <div className="divide-y divide-border-subtle rounded-card bg-card shadow-[inset_0_0_0_1px_var(--border)]">
                        {diagnostics.items.length === 0 ? (
                          <div className="px-3 py-2 text-xs text-muted-foreground">
                            {eventsText.noRulesTriggered}
                          </div>
                        ) : (
                          [...diagnostics.items]
                            .sort((a, b) => diagnosticSortRank(a) - diagnosticSortRank(b))
                            .map((item) => {
                              const state: "check" | "ok" | "no" = item.needsContentCheck
                                ? "check"
                                : item.matched
                                  ? "ok"
                                  : "no";
                              const detailLine = localizeDiagnosticDetail(
                                item.detail,
                                Boolean(item.needsContentCheck),
                              );
                              return (
                                <div
                                  key={item.automationID}
                                  data-diag-state={state}
                                  className="px-3 py-1.5 text-[12.5px]"
                                >
                                  <div className="flex min-h-5 items-center gap-2">
                                    <span
                                      aria-hidden="true"
                                      className={cn(
                                        "size-[7px] shrink-0 rounded-full",
                                        state === "ok"
                                          ? "bg-success"
                                          : state === "check"
                                            ? "bg-background inset-ring-[1.5px] inset-ring-muted-foreground"
                                            : "bg-faint",
                                      )}
                                    />
                                    <span
                                      className={cn(
                                        "min-w-0 truncate",
                                        state === "no" ? "text-muted-foreground" : "text-foreground",
                                      )}
                                    >
                                      {item.name || item.automationID}
                                    </span>
                                    {item.ruleUpdatedAfterEvent && (
                                      <span
                                        title={formatMessage(eventsText.ruleModifiedAt, {
                                          time: formatMdHm(item.ruleUpdatedAt),
                                        })}
                                        className="inline-flex h-5 shrink-0 items-center rounded-pill bg-warning-soft px-2 text-[11.5px] font-medium text-warning shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--warning)_30%,transparent)] whitespace-nowrap"
                                      >
                                        {eventsText.ruleModified}
                                      </span>
                                    )}
                                    <span className="flex-1" />
                                    {state === "check" ? (
                                      <span className="inline-flex h-5 shrink-0 items-center rounded-pill bg-muted px-2 text-[11.5px] font-medium whitespace-nowrap text-muted-foreground shadow-[inset_0_0_0_1px_var(--border)]">
                                        {eventsText.diagPendingContentCheck}
                                      </span>
                                    ) : (
                                      <span
                                        className={cn(
                                          "shrink-0 whitespace-nowrap",
                                          state === "ok" ? "text-success" : "text-muted-foreground",
                                        )}
                                      >
                                        {diagnosticReasonLabel(item.reason, item.matched)}
                                      </span>
                                    )}
                                  </div>
                                  {detailLine && (
                                    <p className="mt-0.5 mb-0.5 pl-[15px] text-xs leading-relaxed text-muted-foreground wrap-anywhere">
                                      {detailLine}
                                    </p>
                                  )}
                                </div>
                              );
                            })
                        )}
                      </div>
                    </div>
                  )}
                </div>
              </section>
            )}

            <section className="relative grid grid-cols-[28px_minmax(0,1fr)] gap-x-3 pb-1">
              <span
                className={cn(
                  "flex size-7 items-center justify-center rounded-full",
                  hookHasBad
                    ? "bg-destructive-soft text-destructive"
                    : hookHasWarn
                      ? "bg-warning-soft text-warning"
                      : hookHasOk
                        ? "bg-success-soft text-success"
                        : "bg-muted text-muted-foreground",
                )}
              >
                <WebhookIcon className="size-3.5" aria-hidden />
              </span>
              <div className="min-w-0">
                <div className="mb-2 flex min-h-7 items-center gap-2">
                  <h2 className="flex-1 text-[13px] font-semibold text-foreground">
                    {eventsText.sectionWebhook}
                  </h2>
                </div>

                {calls.length + drops.length > 0 ? (
                  <div className="divide-y divide-border-subtle rounded-card bg-card shadow-[inset_0_0_0_1px_var(--border)]">
                    {drops.map((drop) => (
                      <Link
                        key={drop.dropID}
                        to="/webhooks/$webhookID"
                        params={{ webhookID: drop.webhookID }}
                        className="flex min-h-9 w-full items-center gap-2.5 rounded-t-card bg-warning-soft px-3 text-[12.5px] text-warning hover:opacity-90"
                      >
                        <AlertTriangle className="size-[15px] shrink-0" aria-hidden />
                        <span className="min-w-0 flex-1 truncate text-foreground">
                          {formatMessage(eventsText.dropWindowRow, {
                            span: formatDropSpan(drop.startedAt, drop.endedAt),
                            count: drop.dropped,
                          })}
                        </span>
                        <span className="shrink-0 truncate text-warning">
                          {drop.webhookName || drop.webhookID}
                        </span>
                      </Link>
                    ))}

                    {calls.map((call) => {
                      const wh = webhooksByID.get(call.webhookID);
                      const targetName = wh ? webhookName(wh) : call.webhookID;
                      const isExpanded = openCallID === call.id;
                      const isConfirming = confirmCallID === call.id;
                      const isDisabled = !wh || wh.status !== "enabled" || redeliverMutation.isPending;
                      const isOk = call.status === "succeeded";
                      const badgeClass = isOk
                        ? "text-success"
                        : call.statusCode > 0
                          ? "bg-destructive-soft text-destructive shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--destructive)_25%,transparent)]"
                          : "bg-warning-soft text-warning shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--warning)_30%,transparent)]";

                      return (
                        <div key={call.id}>
                          <div className="relative flex min-h-10 items-center gap-2 px-3 text-[13px]">
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              onClick={() => {
                                setOpenCallID(isExpanded ? "" : call.id);
                                setConfirmCallID("");
                              }}
                              className="flex h-10 min-w-0 flex-1 items-center gap-2 text-left"
                            >
                              {isExpanded ? (
                                <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                              ) : (
                                <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                              )}
                              <span className="min-w-0 truncate font-medium text-foreground">
                                {targetName}
                              </span>
                              {call.attemptNo > 1 && (
                                <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">
                                  #{call.attemptNo}
                                </span>
                              )}
                            </button>
                            <span className="shrink-0 text-xs text-muted-foreground tabular whitespace-nowrap">
                              {formatMsDuration(call.durationMs)}
                            </span>
                            <span
                              className={cn(
                                "inline-flex h-5 shrink-0 items-center rounded-pill px-2 text-[11.5px] font-medium tabular whitespace-nowrap",
                                badgeClass,
                              )}
                            >
                              {call.statusCode || eventsText.dotWarn}
                            </span>
                            <Popover
                              open={isConfirming}
                              onOpenChange={(open) => setConfirmCallID(open ? call.id : "")}
                            >
                              <PopoverTrigger asChild>
                                <Button
                                  type="button"
                                  variant="outline"
                                  size="sm"
                                  disabled={isDisabled}
                                >
                                  {eventsText.redeliver}
                                </Button>
                              </PopoverTrigger>
                              <PopoverContent
                                side="top"
                                align="end"
                                className="w-auto min-w-[200px] p-3 text-[12.5px]"
                              >
                                <div role="dialog" aria-label={eventsText.redeliver} className="flex flex-col gap-2.5 whitespace-nowrap">
                                  <span>{eventsText.redeliverConfirm}</span>
                                  <div className="flex items-center justify-end gap-1.5">
                                    <Button
                                      type="button"
                                      variant="ghost"
                                      size="sm"
                                      onClick={() => setConfirmCallID("")}
                                    >
                                      {shared.cancel}
                                    </Button>
                                    <Button
                                      type="button"
                                      size="sm"
                                      disabled={redeliverMutation.isPending}
                                      onClick={() =>
                                        redeliverMutation.mutate({
                                          webhookID: call.webhookID,
                                          callID: call.id,
                                        })
                                      }
                                    >
                                      {eventsText.redeliver}
                                    </Button>
                                  </div>
                                </div>
                              </PopoverContent>
                            </Popover>
                          </div>

                          {isExpanded && call.error && (
                            <p className="-mt-1 px-3 pb-2.5 pl-9 font-mono text-xs text-destructive wrap-anywhere">
                              {call.error}
                            </p>
                          )}

                          {isExpanded && (
                            <div className="grid gap-3 px-3 pt-1 pb-3.5 pl-9">
                              <div>
                                <div className="flex h-7 items-center gap-1.5 text-[11.5px] font-medium text-muted-foreground">
                                  <span>{eventsText.requestHeading}</span>
                                  <span className="flex-1" />
                                  <Link
                                    to="/webhooks/$webhookID"
                                    params={{ webhookID: call.webhookID }}
                                    className="text-[11.5px] font-medium text-foreground hover:underline"
                                  >
                                    {eventsText.viewWebhook}
                                  </Link>
                                </div>
                                <pre className="max-h-60 overflow-auto rounded-control bg-muted px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap text-foreground wrap-anywhere">
                                  {callRequestPreview(call)}
                                </pre>
                              </div>
                              {(call.responseBody || call.error) && (
                                <div>
                                  <div className="flex h-7 items-center gap-1.5 text-[11.5px] font-medium text-muted-foreground">
                                    <span>{eventsText.responseHeading}</span>
                                  </div>
                                  <pre
                                    className={cn(
                                      "max-h-60 overflow-auto rounded-control bg-muted px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere",
                                      call.error && !call.responseBody ? "text-destructive" : "text-foreground",
                                    )}
                                  >
                                    {call.responseBody ? formatExactJSON(call.responseBody) : call.error}
                                  </pre>
                                </div>
                              )}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                ) : (
                  <p className="text-[13px] text-muted-foreground">{eventsText.noDeliveries}</p>
                )}
              </div>
            </section>
          </div>
        ) : null}
      </div>
    </aside>
  );
}

function SourceResourceCard({
  kind,
  id,
  eventType,
  channelsByID,
  webhooksByID,
  onFilterChannel,
}: {
  kind: string;
  id: string;
  eventType: string;
  channelsByID: ReadonlyMap<string, Channel>;
  webhooksByID: ReadonlyMap<string, Webhook>;
  onFilterChannel?: (channelID: string) => void;
}) {
  if (kind === "run") {
    return (
      <Link
        to="/runs/$runID"
        params={{ runID: id }}
        className="mb-2.5 flex min-h-[52px] w-full items-center gap-2.5 rounded-card bg-card px-3 text-[13px] shadow-[inset_0_0_0_1px_var(--border)] transition-colors hover:bg-hover"
      >
        <Zap className="size-4 shrink-0 text-event-run" aria-hidden />
        <span className="min-w-0 flex-1">
          <span className="block truncate font-medium text-foreground">{eventsText.sourceRunCard}</span>
          <span className="block truncate font-mono text-xs text-muted-foreground">{id}</span>
        </span>
        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      </Link>
    );
  }
  if (kind === "outbox") {
    return (
      <Link
        to="/outbox/$outboxID"
        params={{ outboxID: id }}
        className="mb-2.5 flex min-h-[52px] w-full items-center gap-2.5 rounded-card bg-card px-3 text-[13px] shadow-[inset_0_0_0_1px_var(--border)] transition-colors hover:bg-hover"
      >
        <Send className="size-4 shrink-0 text-event-outbox" aria-hidden />
        <span className="min-w-0 flex-1">
          <span className="block truncate font-medium text-foreground">{eventsText.sourceOutboxCard}</span>
          <span className="block truncate font-mono text-xs text-muted-foreground">{id}</span>
        </span>
        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      </Link>
    );
  }
  if (kind === "pending_action") {
    return (
      <Link
        to="/attention/$itemID"
        params={{ itemID: id }}
        className="mb-2.5 flex min-h-[52px] w-full items-center gap-2.5 rounded-card bg-card px-3 text-[13px] shadow-[inset_0_0_0_1px_var(--border)] transition-colors hover:bg-hover"
      >
        <AlertCircle className="size-4 shrink-0 text-event-run" aria-hidden />
        <span className="min-w-0 flex-1">
          <span className="block truncate font-medium text-foreground">
            {eventsText.sourcePendingActionCard}
          </span>
          <span className="block truncate font-mono text-xs text-muted-foreground">{id}</span>
        </span>
        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      </Link>
    );
  }
  if (kind === "webhook") {
    const wh = webhooksByID.get(id);
    const isTest = eventType === "webhook.test";
    return (
      <Link
        to="/webhooks/$webhookID"
        params={{ webhookID: id }}
        className="mb-2.5 flex min-h-[52px] w-full items-center gap-2.5 rounded-card bg-card px-3 text-[13px] shadow-[inset_0_0_0_1px_var(--border)] transition-colors hover:bg-hover"
      >
        <WebhookIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
        <span className="min-w-0 flex-1">
          <span className="flex items-center gap-1.5">
            <span className="truncate font-medium text-foreground">
              {wh ? webhookName(wh) : eventsText.sourceWebhookCard}
            </span>
            {isTest && (
              <span className="inline-flex h-4 shrink-0 items-center rounded-pill bg-muted px-1.5 text-[11px] font-medium text-muted-foreground">
                {eventsText.sourceTestCard}
              </span>
            )}
          </span>
          <span className="block truncate font-mono text-xs text-muted-foreground">{id}</span>
        </span>
        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      </Link>
    );
  }
  if (kind === "bot") {
    return (
      <Link
        to="/bots/$botID"
        params={{ botID: id }}
        className="mb-2.5 flex min-h-[52px] w-full items-center gap-2.5 rounded-card bg-card px-3 text-[13px] shadow-[inset_0_0_0_1px_var(--border)] transition-colors hover:bg-hover"
      >
        <Bot className="size-4 shrink-0 text-event-bot" aria-hidden />
        <span className="min-w-0 flex-1">
          <span className="block truncate font-medium text-foreground">{eventsText.sourceBotCard}</span>
          <span className="block truncate font-mono text-xs text-muted-foreground">{id}</span>
        </span>
        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      </Link>
    );
  }
  if (kind === "channel") {
    const ch = channelsByID.get(id);
    return (
      <button
        type="button"
        onClick={() => onFilterChannel?.(id)}
        className="mb-2.5 flex min-h-[52px] w-full items-center gap-2.5 rounded-card bg-card px-3 text-left text-[13px] shadow-[inset_0_0_0_1px_var(--border)] transition-colors hover:bg-hover"
      >
        <ChannelIcon type={ch?.type} icon={ch?.icon} size={16} tone="tinted" />
        <span className="min-w-0 flex-1">
          <span className="block truncate font-medium text-foreground">
            {ch ? channelLabel(ch) : eventsText.sourceChannelCard}
          </span>
          <span className="block truncate font-mono text-xs text-muted-foreground">{id}</span>
        </span>
        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      </button>
    );
  }
  const isTest = kind === "webhook_test" || kind === "test";
  return (
    <div className="mb-2.5 flex min-h-[52px] w-full items-center gap-2.5 rounded-card bg-card px-3 text-[13px] shadow-[inset_0_0_0_1px_var(--border)]">
      {isTest ? (
        <WebhookIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
      ) : (
        <Puzzle className="size-4 shrink-0 text-muted-foreground" aria-hidden />
      )}
      <span className="min-w-0 flex-1">
        <span className="block truncate font-medium text-foreground">
          {isTest ? eventsText.sourceTestCard : eventsText.sourcePluginCard}
        </span>
        <span className="block truncate font-mono text-xs text-muted-foreground">{id}</span>
      </span>
    </div>
  );
}
