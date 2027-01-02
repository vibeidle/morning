import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  AlertTriangle,
  CheckCircle2,
  ChevronRight,
  CircleAlert,
  CornerDownRight,
  ListChecks,
  RotateCw,
  Send,
  Webhook,
} from "lucide-react";
import { useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { SegmentedControl, type SegmentedOption } from "@/components/automations/guided-form";
import { ChannelIcon } from "@/components/channel-icon";
import { PageHeader } from "@/components/layout/page";
import {
  SettingsListCard,
  SettingsPageContent,
  SettingsPageShell,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, Skeleton } from "@/components/ui/display";
import { Tip } from "@/components/ui/menu";
import { ApiError, errorMessage } from "@/lib/api";
import {
  actionLabelForAlert,
  alertDestinationHref,
  clearTipForAlert,
  formatAlertFacts,
  formatAlertTimestamp,
  formatAlertTitle,
  formatFaultDomainLabel,
  formatSuppressedOutboxText,
} from "@/lib/notification-format";
import {
  ackAllNotificationAlerts,
  ackNotificationAlert,
  clearNotificationAlert,
  notificationAlertsQuery,
  notificationKeys,
  scheduleFocusNextAlertAction,
  useMinuteTick,
  useNotificationHealthEvents,
  type NotificationAlertResp,
} from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

type AlertFilter = "all" | "open" | "acked";

function DomainIcon({ item }: { item: NotificationAlertResp }) {
  const domain = item.faultDomain || "";
  if (domain.startsWith("channel:")) {
    return <ChannelIcon type={item.channelType} size={14} tone="tinted" className="shrink-0" />;
  }
  if (domain.startsWith("automation:")) {
    return <ListChecks className="size-3.5 shrink-0" aria-hidden="true" />;
  }
  if (domain.startsWith("webhook:")) {
    return <Webhook className="size-3.5 shrink-0" aria-hidden="true" />;
  }
  return <Send className="size-3.5 shrink-0" aria-hidden="true" />;
}

export default function AdminAlertsPage() {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const toolbarRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const [filter, setFilter] = useState<AlertFilter>("all");
  const [pendingKey, setPendingKey] = useState<string | null>(null);

  const alertsQuery = useQuery(notificationAlertsQuery());
  useNotificationHealthEvents(true);
  const nowMs = useMinuteTick(true);

  const allItems = useMemo(() => alertsQuery.data?.items ?? [], [alertsQuery.data?.items]);
  const unackedItems = useMemo(() => allItems.filter((item) => !item.acknowledgedAt), [allItems]);
  const ackedItems = useMemo(() => allItems.filter((item) => Boolean(item.acknowledgedAt)), [allItems]);
  const shownItems = useMemo(() => {
    if (filter === "open") return unackedItems;
    if (filter === "acked") return ackedItems;
    return allItems;
  }, [ackedItems, allItems, filter, unackedItems]);

  const filterOptions: SegmentedOption<AlertFilter>[] = [
    { value: "all", label: formatMessage(nt("alertsFilterAll"), { count: allItems.length }) },
    { value: "open", label: formatMessage(nt("alertsFilterOpen"), { count: unackedItems.length }) },
    { value: "acked", label: formatMessage(nt("alertsFilterAcked"), { count: ackedItems.length }) },
  ];

  const restoreFocusAfterLeave = (leavingKey: string, actionKind: "ack" | "clear") => {
    const idx = shownItems.findIndex((item) => item.dedupKey === leavingKey);
    const nextItem = idx >= 0 ? shownItems[idx + 1] : undefined;
    scheduleFocusNextAlertAction(listRef.current, toolbarRef.current, nextItem?.dedupKey, actionKind);
  };

  const handleNotFound = (err: unknown): boolean => {
    if (err instanceof ApiError && err.status === 404) {
      toast.info(nt("alertAlreadyResolved"));
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
      return true;
    }
    return false;
  };

  const ackMutation = useMutation({
    mutationFn: ({ dedupKey, acknowledged }: { dedupKey: string; acknowledged: boolean }) =>
      ackNotificationAlert(dedupKey, acknowledged),
    onMutate: ({ dedupKey }) => {
      setPendingKey(dedupKey);
    },
    onSuccess: (_, vars) => {
      toast.success(vars.acknowledged ? nt("alertAckedToast") : nt("alertUnackedToast"));
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
      if ((filter === "open" && vars.acknowledged) || (filter === "acked" && !vars.acknowledged)) {
        restoreFocusAfterLeave(vars.dedupKey, "ack");
      }
    },
    onError: (err) => {
      if (!handleNotFound(err)) {
        toast.error(errorMessage(err));
      }
    },
    onSettled: () => {
      setPendingKey(null);
    },
  });

  const ackAllMutation = useMutation({
    mutationFn: ackAllNotificationAlerts,
    onSuccess: (resp) => {
      const count = resp.acknowledgedCount ?? 0;
      toast.success(
        count === 1
          ? nt("alertAckAllOneToast")
          : formatMessage(nt("alertAckAllManyToast"), { count }),
      );
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const clearMutation = useMutation({
    mutationFn: clearNotificationAlert,
    onMutate: (dedupKey) => {
      setPendingKey(dedupKey);
    },
    onSuccess: (_, dedupKey) => {
      toast.success(nt("alertClearedToast"));
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
      restoreFocusAfterLeave(dedupKey, "clear");
    },
    onError: (err) => {
      if (!handleNotFound(err)) {
        toast.error(errorMessage(err));
      }
    },
    onSettled: () => {
      setPendingKey(null);
    },
  });

  const hasData = alertsQuery.data !== undefined;
  const ackMinWidth = locale === "zh-Hans" ? "min-w-[80px]" : "min-w-[116px]";
  const quietBtnCls = "text-muted-foreground hover:text-foreground";
  const lastUpdatedLabel =
    alertsQuery.dataUpdatedAt > 0
      ? formatAlertTimestamp(new Date(alertsQuery.dataUpdatedAt).toISOString(), nowMs)
      : "";

  return (
    <SettingsPageShell>
      <PageHeader title={nt("alertsPageTitle")} />

      <SettingsPageContent>
        {!hasData && alertsQuery.isPending ? (
          <SettingsListCard>
            <div
              role="status"
              aria-label={nt("alertsLoadingAria")}
              className="flex min-h-[52px] items-center gap-3 px-3.5 py-3"
            >
              <Skeleton className="size-4 rounded-full" />
              <div className="grid flex-1 gap-1.5">
                <Skeleton className="h-3.5 w-52" />
                <Skeleton className="h-3 w-80" />
              </div>
              <Skeleton className="h-7 w-20" />
            </div>
          </SettingsListCard>
        ) : !hasData && alertsQuery.isError ? (
          <div
            role="alert"
            data-alerts-error=""
            className="grid justify-items-start gap-2 rounded-card border p-4 text-sm"
          >
            <p className="flex items-center gap-2 font-medium">
              <AlertTriangle className="size-4 shrink-0 text-destructive" aria-hidden="true" />
              {nt("alertsLoadError")}
            </p>
            <Button variant="outline" size="sm" onClick={() => void alertsQuery.refetch()}>
              <RotateCw />
              {nt("retry")}
            </Button>
            <details className="w-full text-xs text-muted-foreground">
              <summary className="w-fit cursor-pointer">{nt("alertsDetails")}</summary>
              <pre data-locale-data className="mt-1 whitespace-pre-wrap wrap-anywhere">
                {errorMessage(alertsQuery.error)}
              </pre>
            </details>
          </div>
        ) : (
          <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3">
            {alertsQuery.isError && (
              <div
                role="status"
                data-alerts-refresh-error=""
                className="flex items-center justify-between gap-3 text-xs text-muted-foreground"
              >
                <span>{formatMessage(nt("alertsRefreshError"), { time: lastUpdatedLabel })}</span>
                <Button
                  variant="ghost"
                  size="sm"
                  className={quietBtnCls}
                  onClick={() => void alertsQuery.refetch()}
                >
                  {nt("retry")}
                </Button>
              </div>
            )}

            {allItems.length === 0 ? (
              <div role="status" data-alerts-empty="">
                <EmptyState
                  icon={<CheckCircle2 />}
                  title={nt("alertsAllNormal")}
                  description={nt("alertsAllNormalDesc")}
                />
              </div>
            ) : (
              <>
                <div
                  ref={toolbarRef}
                  data-alert-toolbar=""
                  className="flex min-h-8 flex-wrap items-center justify-between gap-2"
                >
                  <SegmentedControl
                    ariaLabel={nt("alertsFilterAria")}
                    value={filter}
                    options={filterOptions}
                    onChange={setFilter}
                  />
                  {unackedItems.length > 0 && (
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={ackAllMutation.isPending}
                      onClick={() => ackAllMutation.mutate()}
                    >
                      {nt("alertsAckAll")}
                    </Button>
                  )}
                </div>

                <div
                  ref={listRef}
                  data-alert-list=""
                  role="list"
                  aria-label={nt("alertsPageTitle")}
                  className="@container min-w-0"
                >
                  <SettingsListCard>
                    {shownItems.length === 0 ? (
                      <div
                        role="status"
                        className="flex min-h-[52px] items-center px-3.5 py-2 text-sm text-muted-foreground"
                      >
                        {filter === "open" ? nt("alertsNoOpen") : nt("alertsNoAcked")}
                      </div>
                    ) : (
                      shownItems.map((item) => {
                        const key = item.dedupKey ?? "";
                        const acked = Boolean(item.acknowledgedAt);
                        const title = formatAlertTitle(item);
                        const domainLabel = formatFaultDomainLabel(item);
                        const facts = formatAlertFacts(item, nowMs);
                        const suppressed = item.suppressedCount ?? 0;
                        const href = alertDestinationHref(item);
                        const clearable = item.kind !== "channel_offline";
                        const rowBusy = pendingKey === key || ackAllMutation.isPending;
                        const suppressedHref = item.sourceID
                          ? `/outbox?status=failed&channelID=${encodeURIComponent(item.sourceID)}`
                          : "/outbox?status=failed";
                        return (
                          <div
                            key={key}
                            role="listitem"
                            data-alert-row=""
                            data-alert-key={key}
                            data-kind={item.kind}
                            data-acknowledged={acked ? "true" : "false"}
                            className="flex flex-wrap items-start gap-x-3 gap-y-2 px-3.5 py-3"
                          >
                            <CircleAlert
                              aria-hidden="true"
                              className={cn(
                                "mt-0.5 size-4 shrink-0",
                                acked ? "text-muted-foreground" : "text-destructive",
                              )}
                            />
                            <div className="grid min-w-0 flex-1 gap-1">
                              <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm font-medium text-foreground">
                                <span data-alert-title="" className="min-w-0 wrap-anywhere">
                                  {title}
                                </span>
                                {acked && (
                                  <Badge tone="neutral">{nt("alertAcknowledgedBadge")}</Badge>
                                )}
                              </span>
                              <span
                                data-alert-meta=""
                                className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground tabular"
                              >
                                <span
                                  data-fault-domain=""
                                  className="inline-flex max-w-full min-w-0 items-center gap-1 rounded-chip border bg-muted/60 px-1.5 py-0.5 text-xs leading-4 text-muted-foreground"
                                >
                                  <DomainIcon item={item} />
                                  <span className="truncate">{domainLabel}</span>
                                </span>
                                <span className="min-w-0 wrap-anywhere">{facts}</span>
                              </span>
                              {suppressed > 0 && (
                                <span
                                  data-alert-suppressed=""
                                  className="flex min-w-0 flex-wrap items-center gap-x-1.5 text-xs text-muted-foreground tabular"
                                >
                                  <CornerDownRight
                                    className="size-3.5 shrink-0"
                                    aria-hidden="true"
                                  />
                                  <span>{formatSuppressedOutboxText(suppressed)}</span>
                                  <a
                                    href={suppressedHref}
                                    onClick={(e) => {
                                      e.preventDefault();
                                      void navigate({ href: suppressedHref });
                                    }}
                                    className="inline-flex items-center gap-0.5 rounded-control font-medium text-foreground outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
                                  >
                                    {nt("actionViewOutbox")}
                                    <ChevronRight className="size-3" aria-hidden="true" />
                                  </a>
                                </span>
                              )}
                            </div>
                            <div
                              data-alert-actions=""
                              className="flex basis-full items-center gap-1 pl-7 @[640px]:shrink-0 @[640px]:basis-auto @[640px]:self-center @[640px]:pl-0"
                            >
                              <Button
                                variant="outline"
                                size="sm"
                                aria-label={formatMessage(nt("actionViewAria"), {
                                  action: actionLabelForAlert(item.kind),
                                  title,
                                })}
                                onClick={() => void navigate({ href })}
                              >
                                {actionLabelForAlert(item.kind)}
                              </Button>
                              <Button
                                variant="ghost"
                                size="sm"
                                data-alert-btn="ack"
                                disabled={rowBusy}
                                className={cn(ackMinWidth, quietBtnCls)}
                                title={acked ? nt("alertUnackTitle") : nt("alertAckTitle")}
                                aria-label={formatMessage(
                                  acked ? nt("alertUnackAria") : nt("alertAckAria"),
                                  { title },
                                )}
                                onClick={() =>
                                  ackMutation.mutate({ dedupKey: key, acknowledged: !acked })
                                }
                              >
                                {acked ? nt("alertUnack") : nt("alertAck")}
                              </Button>
                              {clearable ? (
                                <Tip content={clearTipForAlert(item.kind)}>
                                  <Button
                                    variant="ghost"
                                    size="sm"
                                    data-alert-btn="clear"
                                    disabled={rowBusy}
                                    className={cn("min-w-[52px]", quietBtnCls)}
                                    aria-label={formatMessage(nt("alertClearAria"), { title })}
                                    onClick={() => clearMutation.mutate(key)}
                                  >
                                    {nt("alertClear")}
                                  </Button>
                                </Tip>
                              ) : (
                                <span
                                  data-no-clear=""
                                  aria-hidden="true"
                                  className="hidden w-[52px] @[640px]:block"
                                />
                              )}
                            </div>
                          </div>
                        );
                      })
                    )}
                  </SettingsListCard>
                </div>

                <p data-alert-note="" className="text-xs text-muted-foreground">
                  {nt("alertsNote")}
                </p>
              </>
            )}
          </div>
        )}
      </SettingsPageContent>
    </SettingsPageShell>
  );
}
