import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { NotificationSessionSelect } from "@/components/notifications/notification-session-select";
import {
  SettingsConditionalSavePage,
  SettingsListCard,
  SettingsListRow,
  SettingsLoadErrorCard,
  SettingsSwitchRow,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, Skeleton } from "@/components/ui/display";
import { Checkbox, FormSection, Switch } from "@/components/ui/form";
import { Tip } from "@/components/ui/menu";
import { errorMessage } from "@/lib/api";
import {
  formatDeliveryTimestamp,
  formatDeliveryTitle,
  humanizeDeliveryError,
} from "@/lib/notification-format";
import {
  cloneNotificationConfig,
  fetchNotificationDeliveries,
  hasDesktopNotificationBridge,
  isSameDesktopNotificationConfig,
  isSameIMNotificationConfig,
  isSameNotificationConfig,
  lookupCachedChannelIcon,
  notificationConfigQuery,
  notificationKeys,
  sendDesktopBridgeTest,
  sendNotificationTest,
  updateNotificationConfig,
  useNotificationHealthEvents,
  useRestoreFocusWhenFooterCloses,
  type NotificationChannelKind,
  type NotificationConfigDTO,
  type NotificationSourceFilterDTO,
  type NotificationSourceKey,
} from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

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

function DeliveryStatus({ status }: { status?: string }) {
  switch (status) {
    case "dispatched":
    case "sent":
      return (
        <span data-status="" className="shrink-0 text-xs text-muted-foreground">
          {nt("statusSent")}
        </span>
      );
    case "pending":
      return (
        <span data-status="" className="shrink-0 text-xs text-muted-foreground">
          {nt("statusSending")}
        </span>
      );
    case "skipped":
      return (
        <Badge tone="neutral" className="shrink-0">
          {nt("statusNotSent")}
        </Badge>
      );
    case "failed":
    default:
      return (
        <Badge tone="danger" className="shrink-0">
          {nt("statusFailed")}
        </Badge>
      );
  }
}

const SOURCE_OPTIONS: Array<{
  key: NotificationSourceKey;
  titleKey: "sourceOpsTitle" | "sourceAttentionTitle" | "sourceCustomTitle";
}> = [
  { key: "ops", titleKey: "sourceOpsTitle" },
  { key: "attention", titleKey: "sourceAttentionTitle" },
  { key: "custom", titleKey: "sourceCustomTitle" },
];

function SourceRow({
  consumerKey,
  consumerLabel,
  sources,
  disabled,
  onToggle,
}: {
  consumerKey: NotificationChannelKind;
  consumerLabel: string;
  sources?: NotificationSourceFilterDTO;
  disabled: boolean;
  onToggle: (key: NotificationSourceKey, checked: boolean) => void;
}) {
  return (
    <div
      data-sources={consumerKey}
      role="group"
      aria-label={nt("sourcesHeading")}
      className="flex min-h-[52px] flex-wrap items-center justify-between gap-x-6 px-3.5 py-2"
    >
      <span className="text-sm text-foreground">{nt("sourcesHeading")}</span>
      <div className="flex flex-wrap items-center gap-x-5">
        {SOURCE_OPTIONS.map((opt) => {
          const title = nt(opt.titleKey);
          return (
            <label
              key={opt.key}
              className="inline-flex min-h-8 items-center gap-2 text-sm text-foreground"
            >
              <Checkbox
                aria-label={formatMessage(nt("consumerSwitchAria"), {
                  consumer: consumerLabel,
                  source: title,
                })}
                disabled={disabled}
                checked={Boolean(sources?.[opt.key])}
                onCheckedChange={(checked) => onToggle(opt.key, checked === true)}
              />
              {title}
            </label>
          );
        })}
      </div>
    </div>
  );
}

function TestActionButton({
  consumerLabel,
  cardDirty,
  isSaving,
  isTesting,
  anyTesting,
  onTest,
}: {
  consumerLabel: string;
  cardDirty: boolean;
  isSaving: boolean;
  isTesting: boolean;
  anyTesting: boolean;
  onTest: () => void;
}) {
  const [tipOpen, setTipOpen] = useState(false);
  const blocked = cardDirty || isSaving || anyTesting;
  const btn = (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      loading={isTesting}
      aria-disabled={blocked || undefined}
      aria-label={formatMessage(nt("sendTestAria"), { consumer: consumerLabel })}
      className={cn(
        "mr-1 text-muted-foreground hover:text-foreground",
        blocked && "opacity-50",
      )}
      onClick={() => {
        if (blocked) return;
        onTest();
      }}
    >
      {nt("sendTest")}
    </Button>
  );

  return (
    <Tip
      content={nt("testBlockedTip")}
      open={cardDirty && tipOpen}
      onOpenChange={(next) => setTipOpen(cardDirty && next)}
    >
      {btn}
    </Tip>
  );
}

function ConfigSkeletonRow({ wide }: { wide?: boolean }) {
  return (
    <div className="flex min-h-[52px] items-center justify-between gap-3 px-3.5 py-2">
      <div className="grid flex-1 gap-1.5">
        <Skeleton className={cn("h-3.5", wide ? "w-36" : "w-24")} />
      </div>
      <Skeleton className="h-5 w-9 rounded-full" />
    </div>
  );
}

export default function AdminNotificationsPage() {
  useLocale();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const primarySelectRef = useRef<HTMLButtonElement>(null);

  const configQuery = useQuery(notificationConfigQuery());
  const deliveriesQuery = useInfiniteQuery({
    queryKey: notificationKeys.deliveries(),
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) => fetchNotificationDeliveries(pageParam, pageParam ? 20 : 5),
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
  const desktopDirty =
    configReady && draft !== null && !isSameDesktopNotificationConfig(effectiveDraft, savedConfig);
  const imDirty =
    configReady && draft !== null && !isSameIMNotificationConfig(effectiveDraft, savedConfig);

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
    onMutate: async () => {
      await queryClient.cancelQueries({ queryKey: notificationKeys.config() });
    },
    onSuccess: async (resp) => {
      await queryClient.cancelQueries({ queryKey: notificationKeys.config() });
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
  const showFooter = configReady && (isDirty || isSaving || Boolean(saveErrorRaw));

  useRestoreFocusWhenFooterCloses(showFooter, formRef);

  const updateDraft = (updater: (prev: NotificationConfigDTO) => NotificationConfigDTO) => {
    if (!configReady || isSaving) return;
    setSaveErrorRaw(undefined);
    setDraft((prev) => updater(cloneNotificationConfig(prev ?? savedConfig)));
  };

  const handleSave = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!configReady || isSaving || !isDirty) return;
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
    formRef.current?.focus();
  };

  const handleTest = async (channel: NotificationChannelKind) => {
    const cardDirty = channel === "desktop" ? desktopDirty : imDirty;
    if (!configReady || cardDirty || isSaving || testingChannel !== null) return;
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
            reason: humanizeDeliveryError(res.error) || nt("statusNotSent"),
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
    <SettingsConditionalSavePage
      title={nt("pageTitle")}
      formId="notification-settings"
      showFooter={showFooter}
      isSaving={isSaving}
      saveError={saveErrorRaw ? formatMessage(nt("saveFailed"), { error: saveErrorRaw }) : undefined}
      unsavedLabel={nt("unsavedChanges")}
      cancelLabel={nt("cancel")}
      saveLabel={nt("save")}
      onCancel={handleCancel}
      leaveGuard={leaveGuard}
      discardTitle={nt("discardTitle")}
      discardConfirmLabel={nt("discardConfirm")}
      discardCancelLabel={nt("discardCancel")}
    >
      {!configReady && configQuery.isPending ? (
        <div
          role="status"
          aria-label={nt("configLoadingAria")}
          data-notifications-config-loading=""
          className="grid gap-4"
        >
          <SettingsListCard>
            <ConfigSkeletonRow wide />
            <ConfigSkeletonRow />
            <ConfigSkeletonRow />
          </SettingsListCard>
          <SettingsListCard>
            <ConfigSkeletonRow />
          </SettingsListCard>
        </div>
      ) : !configReady && configQuery.isError ? (
        <SettingsLoadErrorCard
          title={nt("configLoadError")}
          reason={errorMessage(configQuery.error)}
          retryLabel={nt("retry")}
          onRetry={() => void configQuery.refetch()}
          dataAttr={{ "data-notifications-config-error": "" }}
        />
      ) : (
        <form
          id="notification-settings"
          ref={formRef}
          tabIndex={-1}
          aria-label={nt("pageTitle")}
          noValidate
          onSubmit={handleSave}
          className="grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-4 outline-none"
        >
          <div
            data-consumer="desktop"
            role="group"
            aria-label={nt("desktopTitle")}
            className="@container min-w-0"
          >
            <SettingsListCard>
              <SettingsSwitchRow
                title={nt("desktopTitle")}
                description={
                  desktopDenied ? (
                    <span role="alert" className="text-destructive">
                      {nt("desktopDeniedError")}
                    </span>
                  ) : undefined
                }
                control={
                  <>
                    {desktopEnabled && (
                      <TestActionButton
                        consumerLabel={nt("desktopTitle")}
                        cardDirty={desktopDirty}
                        isSaving={isSaving}
                        isTesting={testingChannel === "desktop"}
                        anyTesting={testingChannel !== null}
                        onTest={() => void handleTest("desktop")}
                      />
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
                <SourceRow
                  consumerKey="desktop"
                  consumerLabel={nt("desktopTitle")}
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

              {desktopEnabled && (
                <SettingsSwitchRow
                  title={<span className="font-normal">{nt("soundTitle")}</span>}
                  control={
                    <Switch
                      aria-label={nt("soundTitle")}
                      disabled={isSaving}
                      checked={!desktopCfg?.silent}
                      onCheckedChange={(checked) =>
                        updateDraft((prev) => ({
                          ...prev,
                          desktop: { ...prev.desktop, silent: !checked },
                        }))
                      }
                    />
                  }
                />
              )}
            </SettingsListCard>
          </div>

          <div
            data-consumer="im"
            role="group"
            aria-label={nt("imTitle")}
            className="@container min-w-0"
          >
            <SettingsListCard>
              <SettingsSwitchRow
                title={nt("imTitle")}
                control={
                  <>
                    {imEnabled && (
                      <TestActionButton
                        consumerLabel={nt("imTitle")}
                        cardDirty={imDirty}
                        isSaving={isSaving}
                        isTesting={testingChannel === "im"}
                        anyTesting={testingChannel !== null}
                        onTest={() => void handleTest("im")}
                      />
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
                <div data-field="primary">
                  <SettingsListRow
                    title={
                      <label htmlFor="im-primary" className="font-normal">
                        {nt("imPrimaryLabel")}
                      </label>
                    }
                    description={
                      imPrimaryInvalid ? (
                        <span id="im-primary-error" role="alert" className="text-destructive">
                          {nt("imPrimaryRequired")}
                        </span>
                      ) : undefined
                    }
                    trailing={
                      <div className="w-56 @[480px]:w-80">
                        <NotificationSessionSelect
                          id="im-primary"
                          ref={primarySelectRef}
                          disabled={isSaving}
                          ariaLabel={nt("imPrimaryLabel")}
                          aria-describedby={imPrimaryInvalid ? "im-primary-error" : undefined}
                          aria-invalid={imPrimaryInvalid || undefined}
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
                      </div>
                    }
                  />
                </div>
              )}

              {imEnabled && (
                <div data-field="fallback">
                  <SettingsListRow
                    title={
                      <label htmlFor="im-fallback" className="font-normal">
                        {nt("imFallbackLabel")}
                      </label>
                    }
                    description={
                      imFallbackDuplicate ? (
                        <span id="im-fallback-error" role="alert" className="text-destructive">
                          {nt("imFallbackDuplicate")}
                        </span>
                      ) : undefined
                    }
                    trailing={
                      <div className="w-56 @[480px]:w-80">
                        <NotificationSessionSelect
                          id="im-fallback"
                          allowClear
                          disabled={isSaving}
                          ariaLabel={nt("imFallbackLabel")}
                          aria-describedby={imFallbackDuplicate ? "im-fallback-error" : undefined}
                          aria-invalid={imFallbackDuplicate || undefined}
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
                      </div>
                    }
                  />
                </div>
              )}

              {imEnabled && (
                <SourceRow
                  consumerKey="im"
                  consumerLabel={nt("imTitle")}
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
        </form>
      )}

      {allDeliveries.length > 0 && (
        <div data-history="">
          <FormSection divided={false} title={nt("deliveriesTitle")}>
            <div data-deliveries="">
              <SettingsListCard>
                {allDeliveries.map((item) => {
                  const title = formatDeliveryTitle(item);
                  const metaParts = [
                    formatDeliveryTimestamp(item.createdAt),
                    deliveryChannelLabel(item.channelKind),
                    humanizeDeliveryError(item.error),
                  ].filter(Boolean);
                  return (
                    <div
                      key={item.id}
                      data-delivery=""
                      className="flex min-h-[52px] items-center gap-3 px-3.5 py-2"
                    >
                      <div className="grid min-w-0 flex-1 gap-0.5">
                        <span className="flex min-w-0 items-center gap-1.5 text-sm text-foreground" title={title}>
                          {item.channelType && (
                            <ChannelIcon
                              type={item.channelType}
                              icon={lookupCachedChannelIcon(queryClient, item)}
                              size={14}
                              tone="tinted"
                            />
                          )}
                          <span className="truncate">{title}</span>
                        </span>
                        <span className="text-xs text-muted-foreground tabular wrap-anywhere">
                          {metaParts.join(" · ")}
                        </span>
                      </div>
                      <DeliveryStatus status={item.status} />
                    </div>
                  );
                })}
              </SettingsListCard>
              {hasMoreDeliveries && (
                <div className="mt-2 flex justify-center">
                  <Button
                    type="button"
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
        </div>
      )}
    </SettingsConditionalSavePage>
  );
}
