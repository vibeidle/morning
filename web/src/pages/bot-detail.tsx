import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { MessageSquare, Pencil, Trash2 } from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import {
  AutomationWorkbenchLayout,
  useDetailEscapeBack,
} from "@/components/automations/automation-shell";
import {
  BotsFilterRail,
  resolveBotStatusFilter,
  type BotStatusFilter,
} from "@/components/automations/bots-rail";
import { DetailBackBreadcrumb, DetailStepper } from "@/components/automations/workbench-ui";
import {
  BotDetailArticle,
  extractBotReferenceConflict,
  formatBotDisableToast,
} from "@/components/bots/bot-detail-content";
import { BotEditDialog } from "@/components/bots/bot-edit-dialog";
import {
  PluginDetachBotDialog,
  PluginDisableBotDialog,
  PluginForkDialog,
} from "@/components/plugins/plugin-dialogs";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Automation, type Bot, type Page as ListPage, type Schemas } from "@/lib/api";
import { attentionKeys } from "@/lib/attention";
import { useSession } from "@/lib/auth";
import { automationKeys } from "@/lib/automations";
import {
  botKeys,
  matchesBotSearch,
  useBot,
  useBots,
  useBotsLive,
  type BotDisableResp,
  type BotEnableResp,
  type BotReferenceConflict,
  type UpdateBotReq,
} from "@/lib/bots";
import { pluginDetailQuery, pluginKeys } from "@/lib/plugins";
import { compact, readAllPages } from "@/lib/query";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

const botDetailRoute = getRouteApi("/app/bots/$botID");

export default function BotDetailPage() {
  useLocale();
  const { isAdmin } = useSession();
  const { botID } = botDetailRoute.useParams();
  const search = botDetailRoute.useSearch();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const statusFilter: BotStatusFilter = resolveBotStatusFilter(search.filter);
  const keyword = search.q ?? "";

  const [editDialogOpen, setEditDialogOpen] = useState(false);
  const [editDirty, setEditDirty] = useState(false);
  const [soulDirty, setSoulDirty] = useState(false);
  const [soulEditing, setSoulEditing] = useState(false);
  const [confirmDisable, setConfirmDisable] = useState(false);
  const [impactDisableOpen, setImpactDisableOpen] = useState(false);
  const [detachBotOpen, setDetachBotOpen] = useState(false);
  const [forkOpen, setForkOpen] = useState(false);
  const [savingModel, setSavingModel] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleteConflict, setDeleteConflict] = useState<BotReferenceConflict | null>(null);

  const leaveGuard = useDirtyLeaveGuard(soulDirty || editDirty);

  useBotsLive(isAdmin);
  const botsQuery = useBots(isAdmin);
  const botQuery = useBot(botID, isAdmin);
  const automationsQuery = useQuery({
    queryKey: automationKeys.flatList(),
    enabled: isAdmin,
    staleTime: 30_000,
    queryFn: () =>
      readAllPages<Automation>((cursor) =>
        unwrap<ListPage<Automation>>(
          client.GET("/api/v1/automations", { params: { query: { after: cursor, limit: 200 } } }),
        ),
      ),
  });

  const allBots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const counts = useMemo(() => {
    let enabled = 0;
    let disabled = 0;
    for (const b of allBots) {
      if (b.enabled) enabled += 1;
      else disabled += 1;
    }
    return { all: allBots.length, enabled, disabled };
  }, [allBots]);

  const filteredBots = useMemo(() => {
    return allBots.filter((b) => {
      if (statusFilter === "enabled" && !b.enabled) return false;
      if (statusFilter === "disabled" && b.enabled) return false;
      return matchesBotSearch(b, keyword);
    });
  }, [allBots, statusFilter, keyword]);

  const listSearch = useMemo(
    () =>
      compact({
        filter: statusFilter === "all" ? undefined : statusFilter,
        q: keyword.trim() || undefined,
      }),
    [statusFilter, keyword],
  );

  const currentBot = botQuery.data ?? allBots.find((b) => b.id === botID);
  const ownerPluginName = currentBot?.ownerPlugin ?? "";
  const isPluginBot = Boolean(ownerPluginName);
  const isSuspended = Boolean(currentBot?.suspended);

  const pluginDetailQueryRes = useQuery({
    ...pluginDetailQuery(ownerPluginName),
    enabled: Boolean(ownerPluginName && isAdmin),
  });
  const pluginDetail = pluginDetailQueryRes.data;
  const matchedPluginGroup = useMemo(() => {
    if (!currentBot || !pluginDetail) return undefined;
    return pluginDetail.automationGroups.find((g) => g.bot.id === currentBot.id);
  }, [currentBot, pluginDetail]);

  const pluginImpactLoading =
    isPluginBot && (pluginDetailQueryRes.isPending || pluginDetailQueryRes.isRefetching);
  const pluginImpactError =
    isPluginBot &&
    !pluginImpactLoading &&
    (pluginDetailQueryRes.isError || !matchedPluginGroup);
  const pluginImpactReady =
    !isPluginBot ||
    (!pluginDetailQueryRes.isPending &&
      !pluginDetailQueryRes.isFetching &&
      !pluginDetailQueryRes.isError &&
      Boolean(pluginDetail && matchedPluginGroup));

  const copyBlockReason = !isPluginBot
    ? ""
    : pluginImpactLoading
      ? pt("AutoImpactLoading")
      : pluginImpactError
        ? pt("AutoImpactLoadError")
        : pluginDetail?.loadError
          ? pt("AutoNoCopyLoadError")
          : pluginDetail?.approvalRequired
            ? pt("AutoNoCopyPending")
            : pluginDetail && !pluginDetail.enabled
              ? pt("AutoNoCopyDisabled")
              : isSuspended
                ? pt("AutoNoCopySuspended")
                : "";

  const currentIndex = filteredBots.findIndex((b) => b.id === botID);
  const outOfList = Boolean(currentBot) && !botsQuery.isPending && currentIndex < 0;

  const backToList = () => {
    void navigate({ to: "/bots", search: listSearch });
  };

  useDetailEscapeBack(backToList, !soulEditing && !editDialogOpen);

  const stepToIndex = (nextIdx: number) => {
    const target = filteredBots[nextIdx];
    if (!target?.id) return;
    setDeleteConflict(null);
    void navigate({
      to: "/bots/$botID",
      params: { botID: target.id },
      search: listSearch,
      replace: true,
    });
  };

  const selectStatus = (next: BotStatusFilter) => {
    void navigate({
      to: "/bots",
      search: compact({
        filter: next === "all" ? undefined : next,
        q: keyword.trim() || undefined,
      }),
    });
  };

  const syncBotCache = (updated: Bot) => {
    queryClient.setQueryData(botKeys.detail(updated.id), updated);
    queryClient.setQueriesData<Bot[]>({ queryKey: ["bots", "list"] }, (prev) =>
      Array.isArray(prev) ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev,
    );
  };

  const handleSaveProfile = async (body: UpdateBotReq) => {
    if (!currentBot) return;
    const updated = await unwrap<Bot>(
      client.PATCH("/api/v1/bots/{botID}", {
        params: { path: { botID: currentBot.id } },
        body,
      }),
    );
    syncBotCache(updated);
    void queryClient.invalidateQueries({ queryKey: botKeys.all() });
    toast.success(liveCopy(() => workbenchText.botsSavedToast));
  };

  const enableMutation = useMutation({
    mutationFn: (bot: Bot) =>
      unwrap<BotEnableResp>(
        client.POST("/api/v1/bots/{botID}/enable", { params: { path: { botID: bot.id } } }),
      ),
    onSuccess: (resp) => {
      syncBotCache(resp.bot);
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
      toast.success(
        liveCopy(() =>
          (resp.expiredOnceSchedules ?? 0) > 0
            ? formatMessage(workbenchText.botsEnabledWithExpiredToast, {
                name: resp.bot.name,
                count: resp.expiredOnceSchedules ?? 0,
              })
            : formatMessage(workbenchText.botsEnabledToast, { name: resp.bot.name }),
        ),
      );
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const disableMutation = useMutation({
    mutationFn: (bot: Bot) =>
      unwrap<BotDisableResp>(
        client.POST("/api/v1/bots/{botID}/disable", { params: { path: { botID: bot.id } } }),
      ),
    onSuccess: (resp) => {
      setConfirmDisable(false);
      syncBotCache(resp.bot);
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
      toast.success(liveCopy(() => formatBotDisableToast(resp)));
    },
    onError: (err) => {
      setConfirmDisable(false);
      toast.error(errorMessage(err));
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (bot: Bot) =>
      unwrap(client.DELETE("/api/v1/bots/{botID}", { params: { path: { botID: bot.id } } })),
    onSuccess: (_data, bot) => {
      setConfirmDelete(false);
      setDeleteConflict(null);
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      toast.success(liveCopy(() => formatMessage(workbenchText.botsDeletedToast, { name: bot.name })));
      leaveGuard.allowNextNavigation();
      void navigate({ to: "/bots", search: listSearch, replace: true });
    },
    onError: (err) => {
      setConfirmDelete(false);
      const conflict = extractBotReferenceConflict(err);
      if (conflict) {
        setDeleteConflict(conflict);
        toast.error(errorMessage(err));
      } else {
        toast.error(errorMessage(err));
      }
    },
  });

  const handleModelChange = async (nextModel: string) => {
    if (!currentBot || savingModel) return;
    setSavingModel(true);
    try {
      const updated = await unwrap<Bot>(
        client.PATCH("/api/v1/bots/{botID}", {
          params: { path: { botID: currentBot.id } },
          body: { model: nextModel },
        }),
      );
      syncBotCache(updated);
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      toast.success(liveCopy(() => formatMessage(workbenchText.botsModelUpdatedToast, { name: currentBot.name })));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSavingModel(false);
    }
  };

  const requestDisable = () => {
    if (isPluginBot) {
      if (!pluginImpactReady || !matchedPluginGroup) {
        if (pluginImpactError) {
          toast.error(pt("AutoImpactLoadError"));
        }
        return;
      }
      if (matchedPluginGroup.referencingUserRuleCount > 0 || matchedPluginGroup.referencingChatCount > 0) {
        setImpactDisableOpen(true);
        return;
      }
    }
    setConfirmDisable(true);
  };

  const title = currentBot?.name ?? workbenchText.botsDetailTitle;
  const toggling = enableMutation.isPending || disableMutation.isPending;

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="bots"
        mode="detail"
        headerTitle={title}
        headerBreadcrumb={<DetailBackBreadcrumb listLabel={workbenchText.navBots} title={title} onBack={backToList} />}
        headerActions={
          <div className="flex items-center gap-2">
            <DetailStepper
              index={currentIndex}
              loadedCount={filteredBots.length}
              total={filteredBots.length}
              outOfList={outOfList}
              onPrev={() => stepToIndex(currentIndex - 1)}
              onNext={() => stepToIndex(currentIndex + 1)}
              onBackToList={backToList}
            />
            {currentBot && (
              <>
                {isPluginBot && pluginImpactError && (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => void pluginDetailQueryRes.refetch()}
                  >
                    {pt("AutoImpactRetry")}
                  </Button>
                )}
                {isPluginBot && (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={Boolean(copyBlockReason) || !pluginImpactReady}
                    title={copyBlockReason || undefined}
                    onClick={() => {
                      if (!matchedPluginGroup) return;
                      setDetachBotOpen(true);
                    }}
                  >
                    {pt("Copy")}
                  </Button>
                )}
                <label className="inline-flex h-7 cursor-pointer items-center gap-2 rounded-control px-1.5 text-[12.5px] transition-colors hover:bg-hover">
                  <Switch
                    checked={currentBot.enabled}
                    disabled={toggling || isSuspended || (isPluginBot && currentBot.enabled && !pluginImpactReady)}
                    aria-label={formatMessage(
                      currentBot.enabled ? workbenchText.botsDisableAria : workbenchText.botsEnableAria,
                      { name: currentBot.name },
                    )}
                    onCheckedChange={(nextChecked) => {
                      if (nextChecked) {
                        enableMutation.mutate(currentBot);
                      } else {
                        requestDisable();
                      }
                    }}
                  />
                  <span
                    className={cn(
                      "hidden whitespace-nowrap sm:inline",
                      isSuspended
                        ? "text-warning"
                        : currentBot.enabled
                          ? "text-foreground"
                          : "text-muted-foreground",
                    )}
                  >
                    {isSuspended
                      ? workbenchText.botsStatusSuspended
                      : currentBot.enabled
                        ? workbenchText.botsRailEnabled
                        : workbenchText.botsRailDisabled}
                  </span>
                </label>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 gap-1.5 px-2.5 text-[12.5px]"
                  onClick={() => void navigate({ to: "/assistant", search: { botID: currentBot.id } })}
                >
                  <MessageSquare className="size-3.5" aria-hidden />
                  <span>{workbenchText.botsStartChat}</span>
                </Button>
              </>
            )}
          </div>
        }
        headerMore={
          currentBot && !isPluginBot
            ? [
                {
                  label: workbenchText.botsEditProfileTitle,
                  icon: Pencil,
                  afterClose: true,
                  onClick: () => setEditDialogOpen(true),
                },
                {
                  label: workbenchText.botsDeleteBotAction,
                  icon: Trash2,
                  destructive: true,
                  onClick: () => {
                    setDeleteConflict(null);
                    setConfirmDelete(true);
                  },
                },
              ]
            : undefined
        }
        filterSections={
          <BotsFilterRail
            statusFilter={statusFilter}
            counts={counts}
            onSelectStatus={selectStatus}
          />
        }
      >
        <section aria-label={workbenchText.botsDetailTitle} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
          {botQuery.isPending && !currentBot ? (
            <div className="mx-auto box-content grid max-w-(--doc-width) gap-4 px-6 py-7 sm:px-10">
              <Skeleton className="h-20" />
              <Skeleton className="h-56" />
            </div>
          ) : botQuery.error && !currentBot ? (
            <div className="mx-auto box-content max-w-(--doc-width) px-6 py-7 sm:px-10">
              <LoadError resource="bots" error={botQuery.error} onRetry={() => void botQuery.refetch()} />
            </div>
          ) : currentBot ? (
            <BotDetailArticle
              key={currentBot.id}
              bot={currentBot}
              automations={automationsQuery.data ?? []}
              deleteConflict={deleteConflict}
              savingModel={savingModel}
              onModelChange={isPluginBot ? (m) => void handleModelChange(m) : undefined}
              onSoulDirtyChange={setSoulDirty}
              onSoulEditingChange={setSoulEditing}
            />
          ) : null}
        </section>
      </AutomationWorkbenchLayout>

      {currentBot && (
        <>
          <BotEditDialog
            bot={currentBot}
            open={editDialogOpen}
            onOpenChange={setEditDialogOpen}
            onDirtyChange={setEditDirty}
            onSave={handleSaveProfile}
          />

          <ConfirmDialog
            open={confirmDisable}
            onOpenChange={setConfirmDisable}
            title={formatMessage(workbenchText.botsDisableConfirmTitle, { name: currentBot.name })}
            description={workbenchText.botsDisableConfirmDesc}
            confirmLabel={workbenchText.botsDisableConfirmBtn}
            destructive
            onConfirm={() => {
              disableMutation.mutate(currentBot);
            }}
          />

          <ConfirmDialog
            open={confirmDelete}
            onOpenChange={setConfirmDelete}
            title={formatMessage(workbenchText.botsDeleteConfirmTitle, { name: currentBot.name })}
            description={workbenchText.botsDeleteConfirmDesc}
            confirmLabel={workbenchText.botsDeleteConfirmBtn}
            destructive
            onConfirm={() => {
              deleteMutation.mutate(currentBot);
            }}
          />

          {isPluginBot && (
            <>
              <PluginDisableBotDialog
                group={
                  impactDisableOpen && matchedPluginGroup
                    ? matchedPluginGroup
                    : null
                }
                onClose={() => setImpactDisableOpen(false)}
                onConfirm={async () => {
                  await disableMutation.mutateAsync(currentBot);
                }}
              />

              <PluginDetachBotDialog
                group={detachBotOpen && matchedPluginGroup ? matchedPluginGroup : null}
                onClose={() => setDetachBotOpen(false)}
                onForkWholePlugin={() => setForkOpen(true)}
                onConfirm={async () => {
                  const res = await unwrap<Schemas["http.BotDetachResp"]>(
                    client.POST("/api/v1/bots/{botID}/detach", {
                      params: { path: { botID: currentBot.id } },
                    }),
                  );
                  void queryClient.invalidateQueries({ queryKey: botKeys.all() });
                  void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
                  void queryClient.invalidateQueries({ queryKey: pluginKeys.detail(ownerPluginName) });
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
                pluginName={forkOpen ? ownerPluginName : null}
                onClose={() => setForkOpen(false)}
                onFork={async (newName) => {
                  await unwrap(
                    client.POST("/api/v1/plugins/{name}/fork", {
                      params: { path: { name: ownerPluginName } },
                      body: { newName },
                    }),
                  );
                  void queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
                  toast.success(formatMessage(pt("ForkSucceeded"), { name: newName }));
                  void navigate({ to: "/settings/plugins/installed/$name", params: { name: newName }, search: {} });
                }}
              />
            </>
          )}
        </>
      )}

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={workbenchText.botsDiscardTitle}
        description={workbenchText.botsDiscardDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </>
  );
}
