import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRight } from "lucide-react";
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
  formatDeliveryTimestamp,
  formatDeliveryTitle,
  humanizeDeliveryError,
} from "@/lib/notification-format";
import {
  cloneNotificationConfig,
  DEFAULT_NOTIFICATION_CONFIG,
  fetchNotificationDeliveries,
  hasDesktopNotificationBridge,
  isSameNotificationConfig,
  notificationConfigQuery,
  notificationKeys,
  sendDesktopBridgeTest,
  sendNotificationTest,
  updateNotificationConfig,
  useNotificationHealthEvents,
  type NotificationChannelKind,
  type NotificationConfigDTO,
  type NotificationSourceFilterDTO,
  type NotificationSourceKey,
} from "@/lib/notifications";
import { formatMessage } from "@/locales/format-message";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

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
    default:
      return channel ?? "";
  }
}

const SOURCE_ROWS: Array<{
  key: NotificationSourceKey;
  titleKey: "sourceOpsTitle" | "sourceAttentionTitle" | "sourceCustomTitle";
  descKey: "sourceOpsDesc" | "sourceAttentionDesc" | "sourceCustomDesc";
}> = [
  { key: "ops", titleKey: "sourceOpsTitle", descKey: "sourceOpsDesc" },
  { key: "attention", titleKey: "sourceAttentionTitle", descKey: "sourceAttentionDesc" },
  { key: "custom", titleKey: "sourceCustomTitle", descKey: "sourceCustomDesc" },
];

function SourceGroup({
  consumerKey,
  consumerLabel,
  noneMessage,
  sources,
  disabled,
  onToggle,
}: {
  consumerKey: NotificationChannelKind;
  consumerLabel: string;
  noneMessage: string;
  sources?: NotificationSourceFilterDTO;
  disabled: boolean;
  onToggle: (key: NotificationSourceKey, checked: boolean) => void;
}) {
  const allOff = !sources?.ops && !sources?.attention && !sources?.custom;
  const labelID = `${consumerKey}-sources-label`;
  return (
    <div
      role="group"
      aria-labelledby={labelID}
      data-sources={consumerKey}
      className="px-3.5 pt-3 pb-2"
    >
      <div className="flex flex-wrap items-baseline gap-x-2 pb-1">
        <span id={labelID} className="text-sm font-medium text-foreground">
          {nt("sourcesHeading")}
        </span>
        {allOff && (
          <span role="status" className="text-xs text-muted-foreground">
            {noneMessage}
          </span>
        )}
      </div>
      {SOURCE_ROWS.map((row) => {
        const title = nt(row.titleKey);
        return (
          <div
            key={row.key}
            data-source={row.key}
            className="flex min-h-11 items-center justify-between gap-3 py-1"
          >
            <div className="grid min-w-0 flex-1 gap-0.5">
              <span className="text-sm text-foreground">{title}</span>
              <span className="text-xs text-muted-foreground">{nt(row.descKey)}</span>
            </div>
            <Switch
              aria-label={formatMessage(nt("consumerSwitchAria"), {
                consumer: consumerLabel,
                source: title,
              })}
              disabled={disabled}
              checked={Boolean(sources?.[row.key])}
              onCheckedChange={(checked) => onToggle(row.key, checked)}
            />
          </div>
        );
      })}
    </div>
  );
}

export default function AdminNotificationsPage() {
  useLocale();
  const queryClient = useQueryClient();
  const primarySelectRef = useRef<HTMLButtonElement>(null);

  const configQuery = useQuery(notificationConfigQuery());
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

  const handleSave = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!configReady || isSaving) return;
    setSaveErrorRaw(undefined);

    const im = effectiveDraft.im;
    if (im?.enabled && !im.primary) {
      setImPrimaryInvalid(true);
      primarySelectRef.current?.focus();
      return;
    }
    if (
      im?.enabled &&
      im.primary &&
      im.fallback &&
      im.primary.channelID === im.fallback.channelID &&
      im.primary.sessionID === im.fallback.sessionID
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
          Boolean(savedConfig.desktop?.silent),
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
          toast.success(
            hasDesktopNotificationBridge() ? nt("desktopTestSent") : nt("desktopTestBrowserHint"),
          );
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

  const desktopCfg = effectiveDraft.desktop;
  const imCfg = effectiveDraft.im;
  const desktopEnabled = Boolean(desktopCfg?.enabled);
  const imEnabled = Boolean(imCfg?.enabled);

  return (
    <SettingsPageShell>
      <PageHeader title={nt("pageTitle")} />

      <SettingsPageContent>
        {!configReady && configQuery.isPending ? (
          <div role="status" data-notifications-config-loading="">
            <SettingsListCard>
              <div className="flex min-h-[120px] items-center px-3.5 py-4 text-sm text-muted-foreground">
                {nt("configLoading")}
              </div>
            </SettingsListCard>
          </div>
        ) : !configReady && configQuery.isError ? (
          <div role="alert" data-notifications-config-error="">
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
            className="grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-6"
          >
            {configQuery.isError && (
              <div
                role="alert"
                data-notifications-config-refetch-error=""
                className="flex flex-wrap items-center justify-between gap-3 rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive"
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
              <p
                role="alert"
                className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive"
              >
                {formatMessage(nt("saveFailedPrefix"), { error: saveErrorRaw })}
              </p>
            )}

            <FormSection
              title={nt("desktopSectionTitle")}
              description={nt("desktopSectionDesc")}
              action={
                isDirty && desktopEnabled ? (
                  <span role="status" data-test-blocked="desktop" className="text-xs text-muted-foreground">
                    {nt("saveToTestHint")}
                  </span>
                ) : undefined
              }
            >
              <div data-consumer="desktop">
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
                        {desktopEnabled && (
                          <Button
                            variant="ghost"
                            size="sm"
                            className="text-muted-foreground hover:text-foreground"
                            disabled={isDirty || isSaving || testingChannel !== null}
                            loading={testingChannel === "desktop"}
                            title={isDirty ? nt("saveToTestHint") : undefined}
                            aria-label={formatMessage(nt("sendTestAria"), {
                              consumer: nt("desktopTitle"),
                            })}
                            onClick={() => void handleTest("desktop")}
                          >
                            {nt("sendTest")}
                          </Button>
                        )}
                        <Switch
                          aria-label={nt("desktopTitle")}
                          disabled={isSaving}
                          checked={desktopEnabled}
                          onCheckedChange={(checked) => {
                            setDesktopDenied(false);
                            updateDraft((prev) => ({
                              ...prev,
                              desktop: { ...prev.desktop, enabled: checked },
                            }));
                          }}
                        />
                      </>
                    }
                  />

                  {desktopEnabled && (
                    <SettingsSwitchRow
                      title={nt("silentTitle")}
                      description={nt("silentDescription")}
                      control={
                        <Switch
                          aria-label={nt("silentTitle")}
                          disabled={isSaving}
                          checked={Boolean(desktopCfg?.silent)}
                          onCheckedChange={(checked) =>
                            updateDraft((prev) => ({
                              ...prev,
                              desktop: { ...prev.desktop, silent: checked },
                            }))
                          }
                        />
                      }
                    />
                  )}

                  {desktopEnabled && (
                    <SourceGroup
                      consumerKey="desktop"
                      consumerLabel={nt("desktopTitle")}
                      noneMessage={nt("sourcesNoneDesktop")}
                      sources={desktopCfg?.sources}
                      disabled={isSaving}
                      onToggle={(key, checked) =>
                        updateDraft((prev) => ({
                          ...prev,
                          desktop: {
                            ...prev.desktop,
                            sources: { ...prev.desktop?.sources, [key]: checked },
                          },
                        }))
                      }
                    />
                  )}
                </SettingsListCard>
              </div>
            </FormSection>

            <FormSection
              title={nt("imSectionTitle")}
              description={nt("imSectionDesc")}
              action={
                isDirty && imEnabled ? (
                  <span role="status" data-test-blocked="im" className="text-xs text-muted-foreground">
                    {nt("saveToTestHint")}
                  </span>
                ) : undefined
              }
            >
              <div data-consumer="im">
                <SettingsListCard>
                  <div>
                    <SettingsSwitchRow
                      title={nt("imTitle")}
                      description={nt("imDescription")}
                      control={
                        <>
                          {imEnabled && (
                            <Button
                              variant="ghost"
                              size="sm"
                              className="text-muted-foreground hover:text-foreground"
                              disabled={isDirty || isSaving || testingChannel !== null}
                              loading={testingChannel === "im"}
                              title={isDirty ? nt("saveToTestHint") : undefined}
                              aria-label={formatMessage(nt("sendTestAria"), {
                                consumer: nt("imTitle"),
                              })}
                              onClick={() => void handleTest("im")}
                            >
                              {nt("sendTest")}
                            </Button>
                          )}
                          <Switch
                            aria-label={nt("imTitle")}
                            disabled={isSaving}
                            checked={imEnabled}
                            onCheckedChange={(checked) => {
                              setImPrimaryInvalid(false);
                              setImFallbackDuplicate(false);
                              updateDraft((prev) => ({
                                ...prev,
                                im: { ...prev.im, enabled: checked },
                              }));
                            }}
                          />
                        </>
                      }
                    />

                    {imEnabled && (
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
                                placeholder={nt("imSelectPlaceholder")}
                                value={imCfg?.primary}
                                fallbackInfo={configQuery.data?.imPrimaryInfo}
                                onChange={(next) => {
                                  setImPrimaryInvalid(false);
                                  if (
                                    next &&
                                    imCfg?.fallback &&
                                    next.channelID === imCfg.fallback.channelID &&
                                    next.sessionID === imCfg.fallback.sessionID
                                  ) {
                                    setImFallbackDuplicate(true);
                                  } else {
                                    setImFallbackDuplicate(false);
                                  }
                                  updateDraft((prev) => ({
                                    ...prev,
                                    im: { ...prev.im, primary: next },
                                  }));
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
                                placeholder={nt("imFallbackPlaceholder")}
                                value={imCfg?.fallback}
                                fallbackInfo={configQuery.data?.imFallbackInfo}
                                onChange={(next) => {
                                  if (
                                    next &&
                                    imCfg?.primary &&
                                    next.channelID === imCfg.primary.channelID &&
                                    next.sessionID === imCfg.primary.sessionID
                                  ) {
                                    setImFallbackDuplicate(true);
                                  } else {
                                    setImFallbackDuplicate(false);
                                  }
                                  updateDraft((prev) => ({
                                    ...prev,
                                    im: { ...prev.im, fallback: next },
                                  }));
                                }}
                              />
                            )}
                          </Field>
                        </FormRow>
                      </div>
                    )}
                  </div>

                  {imEnabled && (
                    <SourceGroup
                      consumerKey="im"
                      consumerLabel={nt("imTitle")}
                      noneMessage={nt("sourcesNoneIM")}
                      sources={imCfg?.sources}
                      disabled={isSaving}
                      onToggle={(key, checked) =>
                        updateDraft((prev) => ({
                          ...prev,
                          im: {
                            ...prev.im,
                            sources: { ...prev.im?.sources, [key]: checked },
                          },
                        }))
                      }
                    />
                  )}
                </SettingsListCard>
              </div>
            </FormSection>

            <p data-webhook-note="" className="text-xs leading-5 text-muted-foreground">
              {nt("webhookNotePrefix")}
              <code className="font-mono">system.alert</code>
              {nt("webhookNoteComma")}
              <code className="font-mono">system.attention_reminder</code>
              {nt("webhookNoteOr")}
              <code className="font-mono">system.custom_notification</code>
              {nt("webhookNoteSuffix")}
              <Link
                to="/webhooks"
                className="ml-2 inline-flex items-center gap-0.5 rounded-control font-medium whitespace-nowrap text-foreground outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
              >
                {nt("webhookManageLink")}
                <ChevronRight className="size-3" aria-hidden="true" />
              </Link>
            </p>

            <SettingsStickyFooter
              className="-mx-4 docked:-mx-6"
              left={
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="-ml-1.5 px-1.5 text-muted-foreground hover:text-foreground"
                  title={nt("resetTitle")}
                  disabled={isSaving}
                  onClick={handleReset}
                >
                  {nt("reset")}
                </Button>
              }
              status={
                isDirty ? (
                  <span role="status" className="text-foreground">
                    {nt("unsavedChanges")}
                  </span>
                ) : undefined
              }
              actions={
                <>
                  <Button
                    type="button"
                    variant="outline"
                    disabled={!isDirty || isSaving}
                    onClick={handleCancel}
                  >
                    {nt("cancel")}
                  </Button>
                  <Button
                    type="submit"
                    loading={isSaving}
                    disabled={!isDirty || isSaving}
                  >
                    {nt("save")}
                  </Button>
                </>
              }
            />
          </form>
        )}

        <FormSection title={nt("deliveriesTitle")} description={nt("deliveriesDescription")}>
          <div data-deliveries="">
            <SettingsListCard>
              {allDeliveries.length === 0 ? (
                <div className="flex min-h-[52px] items-center px-3.5 py-2 text-sm text-muted-foreground">
                  {nt("deliveriesEmpty")}
                </div>
              ) : (
                allDeliveries.map((item) => {
                  const badge = deliveryStatusBadge(item.status);
                  const title = formatDeliveryTitle(item);
                  const errText = humanizeDeliveryError(item.error);
                  const metaParts = [
                    formatDeliveryTimestamp(item.createdAt),
                    deliveryCategoryLabel(item.category),
                    deliveryChannelLabel(item.channelKind),
                    errText,
                  ].filter(Boolean);
                  return (
                    <div
                      key={item.id}
                      data-delivery=""
                      className="flex min-h-[52px] items-center gap-3 px-3.5 py-2"
                    >
                      <div className="grid min-w-0 flex-1 gap-0.5">
                        <span className="truncate text-sm text-foreground" title={title}>
                          {title}
                        </span>
                        <span className="text-xs text-muted-foreground tabular wrap-anywhere">
                          {metaParts.join(" · ")}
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
                  disabled={deliveriesQuery.isFetchingNextPage}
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
