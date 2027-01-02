import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { CheckCircle2, CircleAlert } from "lucide-react";
import { useMemo, useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import {
  SettingsConditionalSavePage,
  SettingsListCard,
  SettingsLoadErrorCard,
  SettingsSwitchRow,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Skeleton } from "@/components/ui/display";
import { FormSection, NativeSelect, Switch } from "@/components/ui/form";
import { Tip } from "@/components/ui/menu";
import { ApiError, errorMessage } from "@/lib/api";
import {
  alertDestinationHref,
  clearTipForAlert,
  formatAlertMeta,
  formatAlertTimestamp,
  formatAlertTitle,
  formatOfflineFailedText,
  sortAlertsStable,
} from "@/lib/notification-format";
import {
  alertThresholdOptions,
  clearNotificationAlert,
  cloneAlertConfig,
  countDisabledAlertTypes,
  isSameAlertConfig,
  lookupCachedChannelIcon,
  notificationAlertConfigQuery,
  notificationAlertsQuery,
  notificationKeys,
  scheduleFocusNextAlertView,
  updateNotificationAlertConfig,
  useMarkAlertsSeen,
  useMinuteTick,
  useNotificationHealthEvents,
  useRestoreFocusWhenFooterCloses,
  type NotificationAlertConfigReq,
} from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

function ConditionSkeletonRow({ two, wide }: { two?: boolean; wide?: boolean }) {
  return (
    <div className="flex min-h-[52px] items-center justify-between gap-3 px-3.5 py-2">
      <div className="grid flex-1 gap-1.5">
        <Skeleton className={cn("h-3.5", wide ? "w-36" : "w-24")} />
        {two && <Skeleton className="h-3 w-28" />}
      </div>
      <Skeleton className="h-5 w-9 rounded-full" />
    </div>
  );
}

export default function AdminAlertsPage() {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const listRef = useRef<HTMLDivElement>(null);
  const conditionsFormRef = useRef<HTMLFormElement>(null);

  const [pendingKey, setPendingKey] = useState<string | null>(null);
  const [draft, setDraft] = useState<NotificationAlertConfigReq | null>(null);
  const [saveErrorRaw, setSaveErrorRaw] = useState<string | undefined>();

  const alertsQuery = useQuery(notificationAlertsQuery());
  const alertConfigQuery = useQuery(notificationAlertConfigQuery());
  useNotificationHealthEvents(true);
  const nowMs = useMinuteTick(true);

  const sortedItems = useMemo(
    () => sortAlertsStable(alertsQuery.data?.items ?? []),
    [alertsQuery.data?.items],
  );
  useMarkAlertsSeen(
    sortedItems,
    alertsQuery.isSuccess && sortedItems.length > 0,
    alertsQuery.dataUpdatedAt,
  );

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

  const clearMutation = useMutation({
    mutationFn: clearNotificationAlert,
    onMutate: (dedupKey) => {
      setPendingKey(dedupKey);
    },
    onSuccess: (_, dedupKey) => {
      const idx = sortedItems.findIndex((item) => item.dedupKey === dedupKey);
      const nextItem = idx >= 0 ? sortedItems[idx + 1] : undefined;
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
      scheduleFocusNextAlertView(listRef.current, conditionsFormRef.current, nextItem?.dedupKey);
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 404) {
        toast.info(nt("alertAlreadyResolved"));
        void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
        return;
      }
      toast.error(errorMessage(err));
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
      toast.success(nt("savedToast"));
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
    },
    onError: (err) => {
      setSaveErrorRaw(errorMessage(err));
    },
  });

  const isSavingConditions = saveConditionsMutation.isPending;
  const showFooter = condReady && (isDirty || isSavingConditions || Boolean(saveErrorRaw));

  useRestoreFocusWhenFooterCloses(showFooter, conditionsFormRef);

  const updateDraft = (updater: (prev: NotificationAlertConfigReq) => NotificationAlertConfigReq) => {
    if (!condReady || isSavingConditions) return;
    setSaveErrorRaw(undefined);
    setDraft((prev) => updater(cloneAlertConfig(prev ?? savedAlertConfig)));
  };

  const handleCancelConditions = () => {
    if (isSavingConditions) return;
    setDraft(null);
    setSaveErrorRaw(undefined);
    conditionsFormRef.current?.focus();
  };

  const handleSaveConditions = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!condReady || isSavingConditions || !isDirty) return;
    setSaveErrorRaw(undefined);
    saveConditionsMutation.mutate(cloneAlertConfig(effectiveDraft));
  };

  const hasAlertsData = alertsQuery.data !== undefined;
  const lastUpdatedLabel =
    alertsQuery.dataUpdatedAt > 0
      ? formatAlertTimestamp(new Date(alertsQuery.dataUpdatedAt).toISOString(), nowMs)
      : "";

  const alertContent =
    sortedItems.length === 0 ? (
      <div data-alerts-empty="">
        <SettingsListCard>
          <div role="status" className="flex min-h-[52px] items-center gap-3 px-3.5 py-2 text-sm">
            <CheckCircle2 className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
            <span className="min-w-0 font-medium text-foreground">
              {nt("alertsAllNormal")}
              {disabledTypesCount > 0 && (
                <span data-alerts-off="" className="font-normal text-muted-foreground">
                  {" · "}
                  {disabledTypesCount === 1
                    ? nt("alertsDisabledOne")
                    : formatMessage(nt("alertsDisabledMany"), { count: disabledTypesCount })}
                </span>
              )}
            </span>
          </div>
        </SettingsListCard>
      </div>
    ) : (
      <div
        ref={listRef}
        data-alert-list=""
        role="list"
        aria-label={nt("alertsPageTitle")}
        className="min-w-0"
      >
        <SettingsListCard>
          {sortedItems.map((item) => {
            const key = item.dedupKey ?? "";
            const title = formatAlertTitle(item);
            const meta = formatAlertMeta(item, nowMs);
            const suppressed = item.kind === "channel_offline" ? (item.suppressedCount ?? 0) : 0;
            const href = alertDestinationHref(item);
            const clearable = item.kind !== "channel_offline";
            const rowBusy = pendingKey === key;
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
                className="flex min-h-[52px] items-start gap-3 px-3.5 py-2.5"
              >
                <CircleAlert
                  aria-hidden="true"
                  className="mt-0.5 size-4 shrink-0 text-destructive"
                />
                <div className="grid min-w-0 flex-1 gap-0.5">
                  <span
                    data-alert-title=""
                    className="text-sm font-medium text-foreground wrap-anywhere"
                  >
                    {item.channelType && (
                      <ChannelIcon
                        type={item.channelType}
                        icon={lookupCachedChannelIcon(queryClient, item)}
                        size={14}
                        tone="tinted"
                        className="mr-1.5 inline-flex align-[-2px]"
                      />
                    )}
                    {title}
                  </span>
                  <span
                    data-alert-meta=""
                    className="text-xs text-muted-foreground tabular wrap-anywhere"
                  >
                    {meta}
                    {suppressed > 0 && (
                      <>
                        {" · "}
                        <a
                          href={suppressedHref}
                          data-alert-failed=""
                          onClick={(e) => {
                            e.preventDefault();
                            void navigate({ href: suppressedHref });
                          }}
                          className="rounded-control text-foreground outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
                        >
                          {formatOfflineFailedText(suppressed)}
                        </a>
                      </>
                    )}
                  </span>
                </div>
                <div
                  data-alert-actions=""
                  className="flex shrink-0 items-center gap-1 self-center"
                >
                  {clearable && (
                    <Tip
                      content={clearTipForAlert(
                        item.kind,
                        condReady ? savedAlertConfig.automationFailures.threshold : undefined,
                      )}
                    >
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        data-alert-btn="clear"
                        disabled={rowBusy}
                        className="text-muted-foreground hover:text-foreground"
                        aria-label={formatMessage(nt("alertClearAria"), { title })}
                        onClick={() => clearMutation.mutate(key)}
                      >
                        {nt("alertClear")}
                      </Button>
                    </Tip>
                  )}
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-alert-btn="view"
                    aria-label={formatMessage(nt("alertViewAria"), { title })}
                    onClick={() => void navigate({ href })}
                  >
                    {nt("alertView")}
                  </Button>
                </div>
              </div>
            );
          })}
        </SettingsListCard>
      </div>
    );

  return (
    <SettingsConditionalSavePage
      title={nt("alertsPageTitle")}
      formId="alert-conditions"
      showFooter={showFooter}
      isSaving={isSavingConditions}
      saveError={saveErrorRaw ? formatMessage(nt("saveFailed"), { error: saveErrorRaw }) : undefined}
      unsavedLabel={nt("unsavedChanges")}
      cancelLabel={nt("cancel")}
      saveLabel={nt("save")}
      onCancel={handleCancelConditions}
      leaveGuard={leaveGuard}
      discardTitle={nt("discardTitle")}
      discardConfirmLabel={nt("discardConfirm")}
      discardCancelLabel={nt("discardCancel")}
    >
      {!hasAlertsData && alertsQuery.isPending ? (
        <SettingsListCard>
          <div
            role="status"
            aria-label={nt("alertsLoadingAria")}
            className="flex min-h-[52px] items-center gap-3 px-3.5 py-2.5"
          >
            <Skeleton className="size-4 rounded-full" />
            <div className="grid flex-1 gap-1.5">
              <Skeleton className="h-3.5 w-52" />
              <Skeleton className="h-3 w-28" />
            </div>
            <Skeleton className="h-7 w-12" />
          </div>
        </SettingsListCard>
      ) : !hasAlertsData && alertsQuery.isError ? (
        <SettingsLoadErrorCard
          title={nt("alertsLoadError")}
          reason={errorMessage(alertsQuery.error)}
          retryLabel={nt("retry")}
          onRetry={() => void alertsQuery.refetch()}
          dataAttr={{ "data-alerts-error": "" }}
        />
      ) : alertsQuery.isError ? (
        <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-2">
          <div
            role="status"
            data-alerts-refresh-error=""
            className="flex items-center justify-between gap-3 text-xs text-muted-foreground"
          >
            <span>{formatMessage(nt("alertsRefreshError"), { time: lastUpdatedLabel })}</span>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="text-muted-foreground hover:text-foreground"
              onClick={() => void alertsQuery.refetch()}
            >
              {nt("retry")}
            </Button>
          </div>
          {alertContent}
        </div>
      ) : (
        alertContent
      )}

      <form
        id="alert-conditions"
        ref={conditionsFormRef}
        tabIndex={-1}
        aria-label={nt("conditionsTitle")}
        data-conditions-form=""
        noValidate
        onSubmit={handleSaveConditions}
        className="grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-6 outline-none"
      >
        <div data-alert-conditions="" className="min-w-0">
          <FormSection divided={false} title={nt("conditionsTitle")}>
            {!condReady && alertConfigQuery.isPending ? (
              <div role="status" aria-label={nt("conditionsLoadingAria")} className="grid gap-4">
                <SettingsListCard>
                  <ConditionSkeletonRow two />
                  <ConditionSkeletonRow />
                  <ConditionSkeletonRow />
                  <ConditionSkeletonRow wide />
                </SettingsListCard>
                <SettingsListCard>
                  <ConditionSkeletonRow wide />
                </SettingsListCard>
              </div>
            ) : !condReady && alertConfigQuery.isError ? (
              <SettingsLoadErrorCard
                title={nt("conditionsLoadError")}
                reason={errorMessage(alertConfigQuery.error)}
                retryLabel={nt("retry")}
                onRetry={() => void alertConfigQuery.refetch()}
                dataAttr={{ "data-conditions-error": "" }}
              />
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
                        control={
                          <>
                            {effectiveDraft.automationFailures.enabled && (
                              <NativeSelect
                                id="alert-threshold"
                                aria-label={nt("condThresholdAria")}
                                className={cn("mr-1", locale === "zh-Hans" ? "w-[88px]" : "w-[104px]")}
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
                                    {n === 1
                                      ? nt("condThresholdOptionOne")
                                      : formatMessage(nt("condThresholdOptionMany"), { count: n })}
                                  </option>
                                ))}
                              </NativeSelect>
                            )}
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
                          </>
                        }
                      />
                    </div>

                    <div data-cond="outboxFailed">
                      <SettingsSwitchRow
                        title={nt("condOutboxFailedTitle")}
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
              </>
            )}
          </FormSection>
        </div>
      </form>
    </SettingsConditionalSavePage>
  );
}
