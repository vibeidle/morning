import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { CheckCircle2, ChevronRight, CircleAlert, X } from "lucide-react";
import { useMemo, useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { PageHeader } from "@/components/layout/page";
import { NotificationSessionSelect } from "@/components/notifications/notification-session-select";
import {
  SettingsListCard,
  SettingsPageContent,
  SettingsPageShell,
  SettingsStickyFooter,
  SettingsSwitchRow,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, type Tone } from "@/components/ui/display";
import { Field, FormRow, FormSection, Switch } from "@/components/ui/form";
import { errorMessage } from "@/lib/api";
import {
  cloneNotificationConfig,
  DEFAULT_NOTIFICATION_CONFIG,
  dismissNotificationState,
  fetchNotificationDeliveries,
  hasDesktopNotificationBridge,
  isSameNotificationConfig,
  muteNotificationState,
  notificationConfigQuery,
  notificationHealthQuery,
  notificationKeys,
  sendDesktopBridgeTest,
  sendNotificationTest,
  updateNotificationConfig,
  useNotificationHealthEvents,
  type NotificationChannelKind,
  type NotificationConfigDTO,
  type NotificationSourceKey,
  type NotificationStateResp,
} from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

function formatShortTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
}

function formatDeliveryTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });
}

function formatMuteUntil(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleString([], { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hour12: false });
}

function formatDurationSince(iso?: string): string {
  if (!iso) return "";
  const start = Date.parse(iso);
  if (!Number.isFinite(start)) return "";
  const mins = Math.max(1, Math.floor((Date.now() - start) / 60_000));
  if (mins < 60) return formatMessage(nt("healthDurationMinutes"), { minutes: mins });
  const hours = Math.floor(mins / 60);
  const remMins = mins % 60;
  if (hours < 24) return formatMessage(nt("healthDurationHours"), { hours, minutes: remMins });
  const days = Math.floor(hours / 24);
  const remHours = hours % 24;
  return formatMessage(nt("healthDurationDays"), { days, hours: remHours });
}

function isMutedActive(item: NotificationStateResp): boolean {
  if (!item.mutedUntil) return false;
  const ts = Date.parse(item.mutedUntil);
  return Number.isFinite(ts) && ts > Date.now();
}

function actionLabelForFault(kind?: string): string {
  switch (kind) {
    case "channel_offline":
      return nt("healthActionChannel");
    case "outbox_failed":
      return nt("healthActionOutbox");
    case "automation_failures":
      return nt("healthActionAutomation");
    case "webhook_drop":
      return nt("healthActionWebhook");
    default:
      return nt("healthActionDefault");
  }
}

function formatFaultMeta(item: NotificationStateResp): string {
  const parts: string[] = [];
  if (item.kind === "outbox_failed") {
    if (item.firstTriggeredAt) {
      parts.push(formatMessage(nt("healthFirstTriggered"), { time: formatShortTime(item.firstTriggeredAt) }));
    }
    if (item.summary) parts.push(item.summary);
  } else {
    if (item.summary) parts.push(item.summary);
    if (item.firstTriggeredAt) {
      const dur = formatDurationSince(item.firstTriggeredAt);
      if (dur) parts.push(dur);
    }
    if (item.lastNotifiedAt) {
      parts.push(formatMessage(nt("healthLastNotified"), { time: formatShortTime(item.lastNotifiedAt) }));
    }
  }
  if (isMutedActive(item)) {
    parts.push(formatMessage(nt("healthMutedUntil"), { time: formatMuteUntil(item.mutedUntil) }));
  }
  return parts.join(" · ");
}

function deliveryStatusBadge(status?: string): { label: string; tone: Tone } {
  switch (status) {
    case "dispatched":
      return { label: nt("statusDispatched"), tone: "primary" };
    case "pending":
      return { label: nt("statusPending"), tone: "outline" };
    case "sent":
      return { label: nt("statusSent"), tone: "success" };
    case "skipped":
      return { label: nt("statusSkipped"), tone: "neutral" };
    case "failed":
    default:
      return { label: nt("statusFailed"), tone: "danger" };
  }
}

function deliveryCategoryLabel(category?: string): string {
  switch (category) {
    case "ops":
      return nt("categoryOps");
    case "attention":
      return nt("categoryAttention");
    case "custom":
      return nt("categoryCustom");
    case "test":
      return nt("categoryTest");
    default:
      return category ?? "";
  }
}

function deliveryChannelLabel(channel?: string): string {
  switch (channel) {
    case "desktop":
      return nt("channelDesktop");
    case "im":
      return nt("channelIM");
    case "webhook":
      return nt("channelWebhook");
    default:
      return channel ?? "";
  }
}

function humanizeDeliveryError(code?: string): string {
  if (!code) return "";
  switch (code) {
    case "im_target_offline":
      return nt("errIMTargetOffline");
    case "im_expired":
      return nt("errIMExpired");
    case "outbox_canceled":
      return nt("errOutboxCanceled");
    case "outbox_failed":
      return nt("errOutboxFailed");
    case "outbox_unavailable":
      return nt("errOutboxUnavailable");
    case "outbox_not_found":
      return nt("errOutboxNotFound");
    default:
      if (/^[a-z0-9_]+$/.test(code)) {
        return formatMessage(nt("errUnknownCode"), { code });
      }
      return code;
  }
}

const ROUTE_SOURCES: Array<{
  key: NotificationSourceKey;
  titleKey: "routeOpsTitle" | "routeAttentionTitle" | "routeCustomTitle";
  descKey: "routeOpsDesc" | "routeAttentionDesc" | "routeCustomDesc";
}> = [
  { key: "ops", titleKey: "routeOpsTitle", descKey: "routeOpsDesc" },
  { key: "attention", titleKey: "routeAttentionTitle", descKey: "routeAttentionDesc" },
  { key: "custom", titleKey: "routeCustomTitle", descKey: "routeCustomDesc" },
];

export default function AdminNotificationsPage() {
  useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const primarySelectRef = useRef<HTMLButtonElement>(null);

  const configQuery = useQuery(notificationConfigQuery());
  const healthQuery = useQuery(notificationHealthQuery());
  const deliveriesQuery = useInfiniteQuery({
    queryKey: notificationKeys.deliveries(),
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) => fetchNotificationDeliveries(pageParam, 50),
    getNextPageParam: (lastPage) =>
      lastPage.hasMore && lastPage.items && lastPage.items.length > 0
        ? lastPage.items[lastPage.items.length - 1]?.id
        : undefined,
  });

  useNotificationHealthEvents(true);

  const configReady = configQuery.data?.config !== undefined;

  const savedConfig = useMemo(
    () => cloneNotificationConfig(configQuery.data?.config),
    [configQuery.data?.config],
  );

  const [draft, setDraft] = useState<NotificationConfigDTO | null>(null);
  const [imPrimaryInvalid, setImPrimaryInvalid] = useState(false);
  const [imFallbackDuplicate, setImFallbackDuplicate] = useState(false);
  const [saveErrorRaw, setSaveErrorRaw] = useState<string | undefined>();
  const [desktopDenied, setDesktopDenied] = useState(false);
  const [testingChannel, setTestingChannel] = useState<NotificationChannelKind | null>(null);

  const effectiveDraft = draft ?? savedConfig;
  const isDirty = configReady && draft !== null && !isSameNotificationConfig(draft, savedConfig);

  const leaveGuard = useDirtyLeaveGuard(isDirty);

  const allDeliveries = useMemo(() => {
    const pages = deliveriesQuery.data?.pages ?? [];
    const seen = new Set<string>();
    const out = [];
    for (const page of pages) {
      for (const item of page.items ?? []) {
        if (item.id && !seen.has(item.id)) {
          seen.add(item.id);
          out.push(item);
        }
      }
    }
    return out;
  }, [deliveriesQuery.data?.pages]);

  const hasMoreDeliveries = Boolean(deliveriesQuery.hasNextPage);

  const saveMutation = useMutation({
    mutationFn: updateNotificationConfig,
    onSuccess: (resp) => {
      queryClient.setQueryData(notificationKeys.config(), resp);
      setDraft(null);
      setImPrimaryInvalid(false);
      setImFallbackDuplicate(false);
      setSaveErrorRaw(undefined);
      toast.success(nt("savedToast"));
    },
    onError: (err) => {
      setSaveErrorRaw(errorMessage(err));
    },
  });

  const isSaving = saveMutation.isPending;

  const updateDraft = (updater: (prev: NotificationConfigDTO) => NotificationConfigDTO) => {
    if (!configReady || isSaving) return;
    setSaveErrorRaw(undefined);
    setDraft((prev) => updater(cloneNotificationConfig(prev ?? savedConfig)));
  };

  const muteMutation = useMutation({
    mutationFn: ({ dedupKey, hours }: { dedupKey: string; hours: number }) =>
      muteNotificationState(dedupKey, hours),
    onSuccess: (_, vars) => {
      void queryClient.invalidateQueries({ queryKey: notificationKeys.health() });
      toast.success(vars.hours > 0 ? nt("healthMutedToast") : nt("healthUnmutedToast"));
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const dismissMutation = useMutation({
    mutationFn: dismissNotificationState,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: notificationKeys.health() });
      toast.success(nt("healthDismissedToast"));
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const handleSave = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!configReady || isSaving) return;
    setSaveErrorRaw(undefined);

    if (effectiveDraft.imEnabled && !effectiveDraft.imPrimary) {
      setImPrimaryInvalid(true);
      primarySelectRef.current?.focus();
      return;
    }
    if (
      effectiveDraft.imPrimary &&
      effectiveDraft.imFallback &&
      effectiveDraft.imPrimary.channelID === effectiveDraft.imFallback.channelID &&
      effectiveDraft.imPrimary.sessionID === effectiveDraft.imFallback.sessionID
    ) {
      setImFallbackDuplicate(true);
      return;
    }

    setImPrimaryInvalid(false);
    setImFallbackDuplicate(false);
    saveMutation.mutate(effectiveDraft);
  };

  const handleCancel = () => {
    if (isSaving) return;
    setDraft(null);
    setImPrimaryInvalid(false);
    setImFallbackDuplicate(false);
    setSaveErrorRaw(undefined);
  };

  const handleReset = () => {
    if (!configReady || isSaving) return;
    setImPrimaryInvalid(false);
    setImFallbackDuplicate(false);
    setSaveErrorRaw(undefined);
    setDraft(cloneNotificationConfig(DEFAULT_NOTIFICATION_CONFIG));
  };

  const handleTest = async (channel: NotificationChannelKind) => {
    if (!configReady || isDirty || isSaving || testingChannel !== null) return;
    setTestingChannel(channel);
    if (channel === "desktop") setDesktopDenied(false);
    try {
      if (channel === "desktop" && hasDesktopNotificationBridge()) {
        const bridgeRes = await sendDesktopBridgeTest(
          nt("pageTitle"),
          nt("desktopTestSent"),
          Boolean(savedConfig.desktopSilent),
        );
        if (bridgeRes?.status === "denied") {
          setDesktopDenied(true);
          return;
        }
        if (bridgeRes?.status === "failed") {
          toast.error(bridgeRes.error || nt("testFailedUnknown"));
          return;
        }
      }
      const res = await sendNotificationTest(channel);
      void queryClient.invalidateQueries({ queryKey: notificationKeys.deliveries() });
      if (res.status === "failed") {
        toast.error(
          formatMessage(nt("testFailedReason"), {
            reason: humanizeDeliveryError(res.error) || nt("testFailedUnknown"),
          }),
        );
      } else if (res.status === "skipped") {
        toast.error(
          formatMessage(nt("testSkippedReason"), {
            reason: humanizeDeliveryError(res.error) || nt("statusSkipped"),
          }),
        );
      } else if (res.status === "pending") {
        toast.success(nt("imTestQueued"));
      } else if (res.status === "sent") {
        toast.success(nt("imTestSent"));
      } else if (res.status === "dispatched") {
        if (channel === "desktop") {
          toast.success(hasDesktopNotificationBridge() ? nt("desktopTestSent") : nt("desktopTestBrowserHint"));
        } else if (channel === "webhook") {
          toast.success(nt("webhookTestDispatched"));
        } else {
          toast.success(nt("imTestSent"));
        }
      } else {
        toast.error(
          formatMessage(nt("testFailedReason"), {
            reason: humanizeDeliveryError(res.error) || nt("testFailedUnknown"),
          }),
        );
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setTestingChannel(null);
    }
  };

  const handleLoadMore = async () => {
    if (!deliveriesQuery.hasNextPage || deliveriesQuery.isFetchingNextPage) return;
    try {
      await deliveriesQuery.fetchNextPage();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const healthItems = healthQuery.data?.items ?? [];

  const updateRoute = (
    source: NotificationSourceKey,
    patch: Partial<{ enabled: boolean; desktop: boolean; im: boolean; webhook: boolean }>,
  ) => {
    updateDraft((prev) => ({
      ...prev,
      routes: {
        ...prev.routes,
        [source]: {
          ...prev.routes?.[source],
          ...patch,
        },
      },
    }));
  };

  return (
    <SettingsPageShell>
      <PageHeader title={nt("pageTitle")} />

      <SettingsPageContent>
        <FormSection
          divided={false}
          title={nt("healthTitle")}
          description={nt("healthDescription")}
        >
          <div data-notifications-health="">
            <SettingsListCard>
              {healthItems.length === 0 ? (
                <div className="flex min-h-[52px] items-center gap-2.5 px-3.5 py-2 text-sm text-muted-foreground">
                  <CheckCircle2 aria-hidden className="size-4 shrink-0 text-muted-foreground" />
                  <span>{nt("healthAllNormal")}</span>
                </div>
              ) : (
                healthItems.map((item) => {
                  const muted = isMutedActive(item);
                  const href = item.link && item.link.startsWith("/") ? item.link : "/admin/notifications";
                  return (
                    <div
                      key={item.dedupKey}
                      className="flex min-h-[52px] flex-wrap items-center gap-3 px-3.5 py-2.5"
                    >
                      <CircleAlert
                        aria-hidden
                        className={cn(
                          "size-4 shrink-0",
                          muted ? "text-muted-foreground" : "text-destructive",
                        )}
                      />
                      <div className="grid min-w-0 flex-1 gap-0.5">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="truncate text-sm font-medium text-foreground">
                            {item.title}
                          </span>
                          {muted && <Badge tone="neutral">{nt("healthMutedBadge")}</Badge>}
                        </div>
                        <span className="text-xs text-muted-foreground">{formatFaultMeta(item)}</span>
                      </div>
                      <div className="ml-auto flex shrink-0 items-center gap-1.5">
                        <Button
                          variant="outline"
                          size="sm"
                          onClick={() => void navigate({ href })}
                        >
                          {actionLabelForFault(item.kind)}
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          className="min-w-[100px]"
                          disabled={muteMutation.isPending}
                          onClick={() =>
                            muteMutation.mutate({
                              dedupKey: item.dedupKey ?? "",
                              hours: muted ? 0 : 24,
                            })
                          }
                        >
                          {muted ? nt("healthUnmute") : nt("healthMute24h")}
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={nt("healthDismissAria")}
                          title={nt("healthDismissAria")}
                          disabled={dismissMutation.isPending}
                          onClick={() => dismissMutation.mutate(item.dedupKey ?? "")}
                        >
                          <X className="size-3.5" aria-hidden />
                        </Button>
                      </div>
                    </div>
                  );
                })
              )}
            </SettingsListCard>
          </div>
        </FormSection>

        {!configReady && configQuery.isPending ? (
          <div
            role="status"
            data-notifications-config-loading=""
            className="border-t border-border-subtle pt-5"
          >
            <SettingsListCard>
              <div className="flex min-h-[120px] items-center px-3.5 py-4 text-sm text-muted-foreground">
                {nt("configLoading")}
              </div>
            </SettingsListCard>
          </div>
        ) : !configReady && configQuery.isError ? (
          <div
            role="alert"
            data-notifications-config-error=""
            className="border-t border-border-subtle pt-5"
          >
            <SettingsListCard>
              <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3 text-sm text-destructive">
                <span>
                  {formatMessage(nt("configLoadFailed"), { error: errorMessage(configQuery.error) })}
                </span>
                <Button variant="outline" size="sm" onClick={() => void configQuery.refetch()}>
                  {nt("retry")}
                </Button>
              </div>
            </SettingsListCard>
          </div>
        ) : (
        <form
          aria-label={nt("pageTitle")}
          noValidate
          onSubmit={handleSave}
          className="grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-6 border-t border-border-subtle pt-5"
        >
          {configQuery.isError && (
            <div
              role="alert"
              data-notifications-config-refetch-error=""
              className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-destructive/30 bg-destructive/10 px-3.5 py-2.5 text-xs text-destructive"
            >
              <span>
                {formatMessage(nt("configLoadFailed"), { error: errorMessage(configQuery.error) })}
              </span>
              <Button variant="outline" size="sm" onClick={() => void configQuery.refetch()}>
                {nt("retry")}
              </Button>
            </div>
          )}
          {saveErrorRaw && (
            <div
              role="alert"
              className="rounded-card border border-destructive/30 bg-destructive/10 px-3.5 py-2.5 text-xs text-destructive"
            >
              {formatMessage(nt("saveFailedPrefix"), { error: saveErrorRaw })}
            </div>
          )}

          <FormSection
            title={nt("channelsTitle")}
            description={nt("channelsDescription")}
            action={
              isDirty ? (
                <span className="text-xs text-muted-foreground">{nt("saveToTestHint")}</span>
              ) : undefined
            }
          >
            <SettingsListCard>
              <SettingsSwitchRow
                title={nt("desktopTitle")}
                description={
                  desktopDenied ? (
                    <span role="alert" className="text-destructive">
                      {nt("desktopDeniedError")}
                    </span>
                  ) : (
                    nt("desktopDescription")
                  )
                }
                control={
                  <>
                    {effectiveDraft.desktopEnabled && (
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={isDirty || isSaving || testingChannel !== null}
                        loading={testingChannel === "desktop"}
                        onClick={() => void handleTest("desktop")}
                      >
                        {nt("sendTest")}
                      </Button>
                    )}
                    <Switch
                      aria-label={nt("desktopTitle")}
                      disabled={isSaving}
                      checked={Boolean(effectiveDraft.desktopEnabled)}
                      onCheckedChange={(checked) => {
                        setDesktopDenied(false);
                        updateDraft((prev) => ({ ...prev, desktopEnabled: checked }));
                      }}
                    />
                  </>
                }
              />

              {effectiveDraft.desktopEnabled && (
                <SettingsSwitchRow
                  title={nt("silentTitle")}
                  description={nt("silentDescription")}
                  control={
                    <Switch
                      aria-label={nt("silentTitle")}
                      disabled={isSaving}
                      checked={Boolean(effectiveDraft.desktopSilent)}
                      onCheckedChange={(checked) =>
                        updateDraft((prev) => ({ ...prev, desktopSilent: checked }))
                      }
                    />
                  }
                />
              )}

              <div className="grid min-w-0">
                <SettingsSwitchRow
                  title={nt("imTitle")}
                  description={nt("imDescription")}
                  control={
                    <>
                      {effectiveDraft.imEnabled && (
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={isDirty || isSaving || testingChannel !== null}
                          loading={testingChannel === "im"}
                          onClick={() => void handleTest("im")}
                        >
                          {nt("sendTest")}
                        </Button>
                      )}
                      <Switch
                        aria-label={nt("imTitle")}
                        disabled={isSaving}
                        checked={Boolean(effectiveDraft.imEnabled)}
                        onCheckedChange={(checked) => {
                          setImPrimaryInvalid(false);
                          setImFallbackDuplicate(false);
                          updateDraft((prev) => ({ ...prev, imEnabled: checked }));
                        }}
                      />
                    </>
                  }
                />

                {effectiveDraft.imEnabled && (
                  <div className="px-3.5 pt-1 pb-4">
                    <FormRow cols={2}>
                      <Field
                        label={nt("imPrimaryLabel")}
                        required
                        fieldKey="imPrimary"
                        error={imPrimaryInvalid ? nt("imPrimaryRequired") : undefined}
                        hint={nt("imPrimaryHint")}
                      >
                        {(props) => (
                          <NotificationSessionSelect
                            ref={primarySelectRef}
                            {...props}
                            disabled={isSaving}
                            ariaLabel={nt("imPrimaryLabel")}
                            value={effectiveDraft.imPrimary}
                            fallbackInfo={configQuery.data?.imPrimaryInfo}
                            onChange={(next) => {
                              setImPrimaryInvalid(false);
                              if (
                                next &&
                                effectiveDraft.imFallback &&
                                next.channelID === effectiveDraft.imFallback.channelID &&
                                next.sessionID === effectiveDraft.imFallback.sessionID
                              ) {
                                setImFallbackDuplicate(true);
                              } else {
                                setImFallbackDuplicate(false);
                              }
                              updateDraft((prev) => ({ ...prev, imPrimary: next }));
                            }}
                          />
                        )}
                      </Field>

                      <Field
                        label={nt("imFallbackLabel")}
                        fieldKey="imFallback"
                        error={imFallbackDuplicate ? nt("imFallbackDuplicate") : undefined}
                        hint={nt("imFallbackHint")}
                      >
                        {(props) => (
                          <NotificationSessionSelect
                            {...props}
                            allowClear
                            disabled={isSaving}
                            ariaLabel={nt("imFallbackLabel")}
                            value={effectiveDraft.imFallback}
                            fallbackInfo={configQuery.data?.imFallbackInfo}
                            onChange={(next) => {
                              if (
                                next &&
                                effectiveDraft.imPrimary &&
                                next.channelID === effectiveDraft.imPrimary.channelID &&
                                next.sessionID === effectiveDraft.imPrimary.sessionID
                              ) {
                                setImFallbackDuplicate(true);
                              } else {
                                setImFallbackDuplicate(false);
                              }
                              updateDraft((prev) => ({ ...prev, imFallback: next }));
                            }}
                          />
                        )}
                      </Field>
                    </FormRow>
                  </div>
                )}
              </div>

              <SettingsSwitchRow
                title={nt("webhookTitle")}
                description={
                  <span>
                    {nt("webhookDescription")}{" "}
                    <Link
                      to="/webhooks"
                      className="inline-flex items-center gap-0.5 font-medium text-foreground hover:underline"
                    >
                      {nt("webhookManageLink")}
                      <ChevronRight aria-hidden className="size-3" />
                    </Link>
                  </span>
                }
                control={
                  <>
                    {effectiveDraft.webhookEnabled && (
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={isDirty || isSaving || testingChannel !== null}
                        loading={testingChannel === "webhook"}
                        onClick={() => void handleTest("webhook")}
                      >
                        {nt("sendTest")}
                      </Button>
                    )}
                    <Switch
                      aria-label={nt("webhookTitle")}
                      disabled={isSaving}
                      checked={Boolean(effectiveDraft.webhookEnabled)}
                      onCheckedChange={(checked) =>
                        updateDraft((prev) => ({ ...prev, webhookEnabled: checked }))
                      }
                    />
                  </>
                }
              />
            </SettingsListCard>
          </FormSection>

          <FormSection title={nt("routingTitle")} description={nt("routingDescription")}>
            <SettingsListCard>
              <div className="overflow-x-auto">
                <table className="w-full min-w-[540px] border-collapse text-left">
                  <thead>
                    <tr className="border-b border-border-subtle text-xs text-muted-foreground">
                      <th scope="col" className="whitespace-nowrap px-3.5 py-2 align-top font-medium">
                        {nt("colSource")}
                      </th>
                      <th
                        scope="col"
                        className="w-[72px] whitespace-nowrap px-2 py-2 text-center align-top font-medium"
                      >
                        {nt("colMaster")}
                      </th>
                      <th
                        scope="col"
                        className="w-[84px] whitespace-nowrap border-l border-border-subtle px-2 py-2 text-center align-top font-medium"
                      >
                        <span className={effectiveDraft.desktopEnabled ? "text-foreground" : ""}>
                          {nt("colDesktop")}
                        </span>
                        {!effectiveDraft.desktopEnabled && (
                          <span className="block text-[11px] font-normal whitespace-nowrap">
                            {nt("colChannelOff")}
                          </span>
                        )}
                      </th>
                      <th
                        scope="col"
                        className="w-[84px] whitespace-nowrap px-2 py-2 text-center align-top font-medium"
                      >
                        <span className={effectiveDraft.imEnabled ? "text-foreground" : ""}>
                          {nt("colIM")}
                        </span>
                        {!effectiveDraft.imEnabled && (
                          <span className="block text-[11px] font-normal whitespace-nowrap">
                            {nt("colChannelOff")}
                          </span>
                        )}
                      </th>
                      <th
                        scope="col"
                        className="w-[84px] whitespace-nowrap px-2 py-2 text-center align-top font-medium"
                      >
                        <span className={effectiveDraft.webhookEnabled ? "text-foreground" : ""}>
                          {nt("colWebhook")}
                        </span>
                        {!effectiveDraft.webhookEnabled && (
                          <span className="block text-[11px] font-normal whitespace-nowrap">
                            {nt("colChannelOff")}
                          </span>
                        )}
                      </th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-border-subtle">
                    {ROUTE_SOURCES.map(({ key, titleKey, descKey }) => {
                      const route = effectiveDraft.routes?.[key];
                      const rowEnabled = Boolean(route?.enabled);
                      const sourceTitle = nt(titleKey);
                      return (
                        <tr key={key}>
                          <th scope="row" className="h-[56px] whitespace-nowrap px-3.5 py-2 align-middle font-normal">
                            <span className="block whitespace-normal text-sm font-medium text-foreground">
                              {sourceTitle}
                            </span>
                            <span className="mt-0.5 block whitespace-normal text-xs text-muted-foreground">
                              {nt(descKey)}
                            </span>
                          </th>
                          <td className="px-2 text-center align-middle">
                            <span className="inline-flex align-middle">
                              <Switch
                                aria-label={formatMessage(nt("routeSwitchAria"), {
                                  source: sourceTitle,
                                  channel: nt("colMaster"),
                                })}
                                disabled={isSaving}
                                checked={rowEnabled}
                                onCheckedChange={(checked) => updateRoute(key, { enabled: checked })}
                              />
                            </span>
                          </td>
                          <td className="border-l border-border-subtle px-2 text-center align-middle">
                            <span className="inline-flex align-middle">
                              <Switch
                                aria-label={formatMessage(nt("routeSwitchAria"), {
                                  source: sourceTitle,
                                  channel: nt("colDesktop"),
                                })}
                                disabled={isSaving || !rowEnabled || !effectiveDraft.desktopEnabled}
                                checked={Boolean(route?.desktop)}
                                onCheckedChange={(checked) => updateRoute(key, { desktop: checked })}
                              />
                            </span>
                          </td>
                          <td className="px-2 text-center align-middle">
                            <span className="inline-flex align-middle">
                              <Switch
                                aria-label={formatMessage(nt("routeSwitchAria"), {
                                  source: sourceTitle,
                                  channel: nt("colIM"),
                                })}
                                disabled={isSaving || !rowEnabled || !effectiveDraft.imEnabled}
                                checked={Boolean(route?.im)}
                                onCheckedChange={(checked) => updateRoute(key, { im: checked })}
                              />
                            </span>
                          </td>
                          <td className="px-2 text-center align-middle">
                            <span className="inline-flex align-middle">
                              <Switch
                                aria-label={formatMessage(nt("routeSwitchAria"), {
                                  source: sourceTitle,
                                  channel: nt("colWebhook"),
                                })}
                                disabled={isSaving || !rowEnabled || !effectiveDraft.webhookEnabled}
                                checked={Boolean(route?.webhook)}
                                onCheckedChange={(checked) => updateRoute(key, { webhook: checked })}
                              />
                            </span>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </SettingsListCard>
          </FormSection>

          <SettingsStickyFooter
            className="-mx-4 docked:-mx-6"
            left={
              <button
                type="button"
                title={nt("resetTitle")}
                disabled={isSaving}
                onClick={handleReset}
                className="rounded-control px-1.5 py-1 text-xs font-medium text-muted-foreground transition-colors outline-none hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50"
              >
                {nt("reset")}
              </button>
            }
            status={isDirty ? nt("unsavedChanges") : undefined}
            actions={
              <>
                <Button
                  variant="outline"
                  disabled={!isDirty || isSaving}
                  onClick={handleCancel}
                >
                  {nt("cancel")}
                </Button>
                <Button
                  type="submit"
                  loading={isSaving}
                  disabled={!isDirty}
                >
                  {nt("save")}
                </Button>
              </>
            }
          />
        </form>
        )}

        <FormSection
          title={nt("deliveriesTitle")}
          description={nt("deliveriesDescription")}
        >
          <div data-notifications-deliveries="">
            <SettingsListCard>
              {allDeliveries.length === 0 ? (
                <div className="flex min-h-[52px] items-center px-3.5 py-2 text-sm text-muted-foreground">
                  {nt("deliveriesEmpty")}
                </div>
              ) : (
                allDeliveries.map((item) => {
                  const badge = deliveryStatusBadge(item.status);
                  const reason = humanizeDeliveryError(item.error);
                  const meta = [
                    formatDeliveryTime(item.createdAt),
                    deliveryCategoryLabel(item.category),
                    deliveryChannelLabel(item.channelKind),
                    reason,
                  ]
                    .filter(Boolean)
                    .join(" · ");
                  return (
                    <div
                      key={item.id}
                      className="flex min-h-[52px] items-center gap-3 px-3.5 py-2"
                    >
                      <div className="grid min-w-0 flex-1 gap-0.5">
                        <span className="truncate text-sm text-foreground" title={item.title}>
                          {item.title}
                        </span>
                        <span className="truncate text-xs text-muted-foreground tabular">
                          {meta}
                        </span>
                      </div>
                      <Badge tone={badge.tone} className="shrink-0">
                        {badge.label}
                      </Badge>
                    </div>
                  );
                })
              )}
            </SettingsListCard>

            {hasMoreDeliveries && (
              <div className="mt-2 flex justify-center">
                <Button
                  variant="ghost"
                  size="sm"
                  className="text-muted-foreground hover:text-foreground"
                  loading={deliveriesQuery.isFetchingNextPage}
                  onClick={() => void handleLoadMore()}
                >
                  {deliveriesQuery.isFetchingNextPage ? nt("loadingMore") : nt("loadMore")}
                </Button>
              </div>
            )}
          </div>
        </FormSection>
      </SettingsPageContent>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={nt("discardTitle")}
        description={nt("discardDescription")}
        confirmLabel={nt("discardConfirm")}
        cancelLabel={nt("discardCancel")}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </SettingsPageShell>
  );
}
