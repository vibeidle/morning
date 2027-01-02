import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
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
import { useId, useMemo, useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { SegmentedControl, type SegmentedOption } from "@/components/automations/guided-form";
import { ChannelIcon } from "@/components/channel-icon";
import { PageHeader } from "@/components/layout/page";
import {
  SettingsListCard,
  SettingsListRow,
  SettingsPageContent,
  SettingsPageShell,
  SettingsStickyFooter,
  SettingsSwitchRow,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, Skeleton } from "@/components/ui/display";
import { FormSection, NativeSelect, Switch } from "@/components/ui/form";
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
  alertThresholdOptions,
  clearNotificationAlert,
  cloneAlertConfig,
  countDisabledAlertTypes,
  isSameAlertConfig,
  notificationAlertConfigQuery,
  notificationAlertsQuery,
  notificationKeys,
  scheduleFocusNextAlertAction,
  updateNotificationAlertConfig,
  useAlertConditionsFooterEffects,
  useMinuteTick,
  useNotificationHealthEvents,
  type NotificationAlertConfigReq,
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

function ConditionSkeletonRow({ width, extra }: { width: string; extra?: boolean }) {
  return (
    <div>
      <div className="flex min-h-[52px] items-center justify-between gap-3 px-3.5 py-2">
        <div className="grid flex-1 gap-1.5">
          <Skeleton className="h-3.5 w-24" />
          <Skeleton className={cn("h-3", width)} />
        </div>
        <Skeleton className="h-5 w-9 rounded-full" />
      </div>
      {extra && (
        <div className="flex items-center justify-between gap-3 px-3.5 pb-3 pl-7">
          <Skeleton className="h-3.5 w-20" />
          <Skeleton className="h-8 w-[88px]" />
        </div>
      )}
    </div>
  );
}

export default function AdminAlertsPage() {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const thresholdSelectId = useId();
  const toolbarRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const conditionsHeadingRef = useRef<HTMLHeadingElement>(null);
  const saveErrorRef = useRef<HTMLParagraphElement>(null);

  const [filter, setFilter] = useState<AlertFilter>("all");
  const [pendingKey, setPendingKey] = useState<string | null>(null);
  const [draft, setDraft] = useState<NotificationAlertConfigReq | null>(null);
  const [saveErrorRaw, setSaveErrorRaw] = useState<string | undefined>();

  const alertsQuery = useQuery(notificationAlertsQuery());
  const alertConfigQuery = useQuery(notificationAlertConfigQuery());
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

  const condReady = alertConfigQuery.data !== undefined;
  const savedAlertConfig = useMemo(
    () => cloneAlertConfig(alertConfigQuery.data),
    [alertConfigQuery.data],
  );
  const effectiveDraft = draft ?? savedAlertConfig;
  const isDirty = condReady && draft !== null && !isSameAlertConfig(draft, savedAlertConfig);
  const disabledTypesCount = condReady ? countDisabledAlertTypes(savedAlertConfig) : 0;
  const thresholdSelectValues = useMemo(
    () =>
      alertThresholdOptions(
        savedAlertConfig.automationFailures.threshold,
        effectiveDraft.automationFailures.threshold,
      ),
    [effectiveDraft.automationFailures.threshold, savedAlertConfig.automationFailures.threshold],
  );

  const leaveGuard = useDirtyLeaveGuard(isDirty);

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

  const saveConditionsMutation = useMutation({
    mutationFn: updateNotificationAlertConfig,
    onMutate: async () => {
      await queryClient.cancelQueries({ queryKey: notificationKeys.alertConfig() });
    },
    onSuccess: async (resp) => {
      await queryClient.cancelQueries({ queryKey: notificationKeys.alertConfig() });
      queryClient.setQueryData(notificationKeys.alertConfig(), resp);
      setDraft(null);
      setSaveErrorRaw(undefined);
      toast.success(nt("conditionsSavedToast"));
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
    },
    onError: (err) => {
      setSaveErrorRaw(errorMessage(err));
    },
  });

  const isSavingConditions = saveConditionsMutation.isPending;
  const showFooter = condReady && (isDirty || isSavingConditions || Boolean(saveErrorRaw));

  useAlertConditionsFooterEffects(showFooter, conditionsHeadingRef, saveErrorRaw, saveErrorRef);

  const updateDraft = (updater: (prev: NotificationAlertConfigReq) => NotificationAlertConfigReq) => {
    if (!condReady || isSavingConditions) return;
    setSaveErrorRaw(undefined);
    setDraft((prev) => updater(cloneAlertConfig(prev ?? savedAlertConfig)));
  };

  const handleCancelConditions = () => {
    if (isSavingConditions) return;
    setDraft(null);
    setSaveErrorRaw(undefined);
    conditionsHeadingRef.current?.focus();
  };

  const handleSaveConditions = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!condReady || isSavingConditions || !isDirty) return;
    setSaveErrorRaw(undefined);
    saveConditionsMutation.mutate(cloneAlertConfig(effectiveDraft));
  };

  const hasAlertsData = alertsQuery.data !== undefined;
  const ackMinWidth = locale === "zh-Hans" ? "min-w-[80px]" : "min-w-[116px]";
  const quietBtnCls = "text-muted-foreground hover:text-foreground";
  const lastUpdatedLabel =
    alertsQuery.dataUpdatedAt > 0
      ? formatAlertTimestamp(new Date(alertsQuery.dataUpdatedAt).toISOString(), nowMs)
      : "";

  return (
    <SettingsPageShell>
      <PageHeader title={nt("alertsPageTitle")} />

      <SettingsPageContent
        className="scroll-pb-16"
        bodyClassName={cn(
          "min-h-full grid-rows-[auto_1fr]",
          showFooter ? "pb-0 docked:pb-0" : "pb-20 docked:pb-20",
        )}
      >
        {!hasAlertsData && alertsQuery.isPending ? (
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
        ) : !hasAlertsData && alertsQuery.isError ? (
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
              <div data-alerts-empty="">
                <SettingsListCard>
                  <div
                    role="status"
                    className="flex min-h-[52px] items-center gap-3 px-3.5 py-2 text-sm"
                  >
                    <CheckCircle2
                      className="size-4 shrink-0 text-muted-foreground"
                      aria-hidden="true"
                    />
                    <span className="min-w-0">
                      <span className="font-medium text-foreground">{nt("alertsAllNormal")}</span>
                      {disabledTypesCount > 0 && (
                        <span
                          data-alerts-off=""
                          className="font-normal text-muted-foreground"
                        >
                          {" · "}
                          {disabledTypesCount === 1
                            ? nt("alertsDisabledOne")
                            : formatMessage(nt("alertsDisabledMany"), {
                                count: disabledTypesCount,
                              })}
                        </span>
                      )}
                    </span>
                  </div>
                </SettingsListCard>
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
                                <Tip
                                  content={clearTipForAlert(
                                    item.kind,
                                    condReady ? savedAlertConfig.automationFailures.threshold : undefined,
                                  )}
                                >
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

        <form
          aria-label={nt("conditionsTitle")}
          data-conditions-form=""
          noValidate
          onSubmit={handleSaveConditions}
          className={cn(
            "grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-6 border-t border-border-subtle pt-5",
            showFooter && "grid-rows-[1fr_auto]",
          )}
        >
          <div data-alert-conditions="" className="min-w-0">
            <FormSection
              title={nt("conditionsTitle")}
              headingRef={conditionsHeadingRef}
              headingTabIndex={-1}
              description={
                <>
                  {nt("conditionsDescPrefix")}
                  <Link
                    to="/admin/notifications"
                    className="rounded-control font-medium text-foreground outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    {nt("conditionsDescLink")}
                  </Link>
                  {nt("conditionsDescSuffix")}
                </>
              }
            >
              {!condReady && alertConfigQuery.isPending ? (
                <div
                  role="status"
                  aria-label={nt("conditionsLoadingAria")}
                  className="grid gap-4"
                >
                  <SettingsListCard>
                    <ConditionSkeletonRow width="w-44" />
                    <ConditionSkeletonRow width="w-52" extra />
                    <ConditionSkeletonRow width="w-40" />
                    <ConditionSkeletonRow width="w-64" />
                  </SettingsListCard>
                  <SettingsListCard>
                    <ConditionSkeletonRow width="w-72" />
                  </SettingsListCard>
                </div>
              ) : !condReady && alertConfigQuery.isError ? (
                <div
                  role="alert"
                  data-conditions-error=""
                  className="grid justify-items-start gap-2 rounded-card border p-4 text-sm"
                >
                  <p className="flex items-center gap-2 font-medium">
                    <AlertTriangle
                      className="size-4 shrink-0 text-destructive"
                      aria-hidden="true"
                    />
                    {nt("conditionsLoadError")}
                  </p>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => void alertConfigQuery.refetch()}
                  >
                    <RotateCw />
                    {nt("retry")}
                  </Button>
                  <details className="w-full text-xs text-muted-foreground">
                    <summary className="w-fit cursor-pointer">{nt("alertsDetails")}</summary>
                    <pre data-locale-data className="mt-1 whitespace-pre-wrap wrap-anywhere">
                      {errorMessage(alertConfigQuery.error)}
                    </pre>
                  </details>
                </div>
              ) : (
                <>
                  <div data-cond-card="types">
                    <SettingsListCard>
                      <div data-cond="channelOffline">
                        <SettingsSwitchRow
                          title={nt("condChannelOfflineTitle")}
                          description={nt("condChannelOfflineDesc")}
                          control={
                            <Switch
                              checked={effectiveDraft.channelOffline.enabled}
                              disabled={isSavingConditions}
                              aria-label={nt("condChannelOfflineTitle")}
                              onCheckedChange={(checked) =>
                                updateDraft((prev) => ({
                                  ...prev,
                                  channelOffline: { enabled: checked },
                                }))
                              }
                            />
                          }
                        />
                      </div>

                      <div data-cond="automationFailures">
                        <SettingsSwitchRow
                          title={nt("condAutomationFailuresTitle")}
                          description={nt("condAutomationFailuresDesc")}
                          control={
                            <Switch
                              checked={effectiveDraft.automationFailures.enabled}
                              disabled={isSavingConditions}
                              aria-label={nt("condAutomationFailuresTitle")}
                              onCheckedChange={(checked) =>
                                updateDraft((prev) => ({
                                  ...prev,
                                  automationFailures: {
                                    ...prev.automationFailures,
                                    enabled: checked,
                                  },
                                }))
                              }
                            />
                          }
                        />
                        {effectiveDraft.automationFailures.enabled && (
                          <div data-cond-threshold="">
                            <SettingsListRow
                              className="min-h-0 pt-0 pb-3 pl-7"
                              title={
                                <label htmlFor={thresholdSelectId} className="font-normal">
                                  {nt("condThresholdLabel")}
                                </label>
                              }
                              trailing={
                                <NativeSelect
                                  id={thresholdSelectId}
                                  className="w-[88px]"
                                  value={String(effectiveDraft.automationFailures.threshold)}
                                  disabled={isSavingConditions}
                                  onChange={(e) => {
                                    const next = Number(e.target.value);
                                    if (Number.isInteger(next) && next >= 1 && next <= 20) {
                                      updateDraft((prev) => ({
                                        ...prev,
                                        automationFailures: {
                                          ...prev.automationFailures,
                                          threshold: next,
                                        },
                                      }));
                                    }
                                  }}
                                >
                                  {thresholdSelectValues.map((n) => (
                                    <option key={n} value={String(n)}>
                                      {formatMessage(nt("condThresholdOption"), { count: n })}
                                    </option>
                                  ))}
                                </NativeSelect>
                              }
                            />
                          </div>
                        )}
                      </div>

                      <div data-cond="outboxFailed">
                        <SettingsSwitchRow
                          title={nt("condOutboxFailedTitle")}
                          description={nt("condOutboxFailedDesc")}
                          control={
                            <Switch
                              checked={effectiveDraft.outboxFailed.enabled}
                              disabled={isSavingConditions}
                              aria-label={nt("condOutboxFailedTitle")}
                              onCheckedChange={(checked) =>
                                updateDraft((prev) => ({
                                  ...prev,
                                  outboxFailed: { enabled: checked },
                                }))
                              }
                            />
                          }
                        />
                      </div>

                      <div data-cond="webhookDrop">
                        <SettingsSwitchRow
                          title={nt("condWebhookDropTitle")}
                          description={nt("condWebhookDropDesc")}
                          control={
                            <Switch
                              checked={effectiveDraft.webhookDrop.enabled}
                              disabled={isSavingConditions}
                              aria-label={nt("condWebhookDropTitle")}
                              onCheckedChange={(checked) =>
                                updateDraft((prev) => ({
                                  ...prev,
                                  webhookDrop: { enabled: checked },
                                }))
                              }
                            />
                          }
                        />
                      </div>
                    </SettingsListCard>
                  </div>

                  <div data-cond-card="repeat">
                    <SettingsListCard>
                      <div data-cond="repeatReminders">
                        <SettingsSwitchRow
                          title={nt("condRepeatRemindersTitle")}
                          description={nt("condRepeatRemindersDesc")}
                          control={
                            <Switch
                              checked={effectiveDraft.repeatReminders}
                              disabled={isSavingConditions}
                              aria-label={nt("condRepeatRemindersTitle")}
                              onCheckedChange={(checked) =>
                                updateDraft((prev) => ({
                                  ...prev,
                                  repeatReminders: checked,
                                }))
                              }
                            />
                          }
                        />
                      </div>
                    </SettingsListCard>
                  </div>

                  {saveErrorRaw && (
                    <p
                      ref={saveErrorRef}
                      role="alert"
                      data-cond-error=""
                      className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive"
                    >
                      {formatMessage(nt("conditionsSaveFailed"), { error: saveErrorRaw })}
                    </p>
                  )}
                </>
              )}
            </FormSection>
          </div>

          {showFooter && (
            <SettingsStickyFooter
              className="-mx-4 docked:-mx-6"
              left={
                <span role="status" className="text-foreground">
                  {nt("unsavedChanges")}
                </span>
              }
              actions={
                <>
                  <Button
                    type="button"
                    variant="outline"
                    disabled={isSavingConditions}
                    onClick={handleCancelConditions}
                  >
                    {nt("cancel")}
                  </Button>
                  <Button type="submit" loading={isSavingConditions} disabled={isSavingConditions}>
                    {nt("save")}
                  </Button>
                </>
              }
            />
          )}
        </form>
      </SettingsPageContent>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={nt("discardTitle")}
        description={nt("conditionsDiscardDescription")}
        confirmLabel={nt("discardConfirm")}
        cancelLabel={nt("discardCancel")}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </SettingsPageShell>
  );
}
