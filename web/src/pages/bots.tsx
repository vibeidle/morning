import { useMutation, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { Bot as BotIcon, Copy, MessageSquare, MoreHorizontal, PauseCircle, Plus, Puzzle, RotateCw } from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import {
  BotsFilterRail,
  resolveBotStatusFilter,
  type BotStatusFilter,
} from "@/components/automations/bots-rail";
import {
  WorkbenchTableToolbar,
  WorkbenchToolbarNewButton,
} from "@/components/automations/workbench-ui";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { formatBotDisableToast } from "@/components/bots/bot-detail-content";
import { ModelSelect } from "@/components/pickers";
import {
  PluginDetachBotDialog,
  PluginDisableBotDialog,
  PluginForkDialog,
} from "@/components/plugins/plugin-dialogs";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Bot, type Schemas } from "@/lib/api";
import { attentionKeys } from "@/lib/attention";
import { automationKeys } from "@/lib/automations";
import { useSession } from "@/lib/auth";
import {
  botKeys,
  matchesBotSearch,
  useBots,
  useBotsLive,
  type BotDisableResp,
  type BotEnableResp,
} from "@/lib/bots";
import { pluginDetailQuery, pluginKeys } from "@/lib/plugins";
import { compact } from "@/lib/query";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import { cn } from "@/lib/utils";
import { botsText } from "@/locales/bots";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { outboxText } from "@/locales/outbox";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

const botsRoute = getRouteApi("/app/bots");

export default function BotsPage() {
  useLocale();
  const { isAdmin } = useSession();
  const search = botsRoute.useSearch();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const statusFilter: BotStatusFilter = resolveBotStatusFilter(search.filter);
  const [keyword, setKeyword] = useState(search.q ?? "");
  const [confirmDisableBot, setConfirmDisableBot] = useState<Bot | null>(null);
  const [impactDisableBot, setImpactDisableBot] = useState<{
    bot: Bot;
    referencingUserRuleCount: number;
    referencingChatCount: number;
  } | null>(null);
  const [detachGroupTarget, setDetachGroupTarget] = useState<{
    ownerPlugin: string;
    botID: string;
    group: Schemas["http.PluginAutomationGroupResp"];
  } | null>(null);
  const [forkPluginName, setForkPluginName] = useState<string | null>(null);
  const [savingModelBotID, setSavingModelBotID] = useState<string | null>(null);
  const [togglingBotID, setTogglingBotID] = useState<string | null>(null);

  useBotsLive(isAdmin);
  const botsQuery = useBots(isAdmin);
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

  const openBot = (botID: string) => {
    void navigate({
      to: "/bots/$botID",
      params: { botID },
      search: listSearch,
    });
  };

  const syncBotCache = (updated: Bot) => {
    queryClient.setQueryData(botKeys.detail(updated.id), updated);
    queryClient.setQueriesData<Bot[]>({ queryKey: ["bots", "list"] }, (prev) =>
      Array.isArray(prev) ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev,
    );
  };

  const enableMutation = useMutation({
    mutationFn: (bot: Bot) => {
      setTogglingBotID(bot.id);
      return unwrap<BotEnableResp>(
        client.POST("/api/v1/bots/{botID}/enable", { params: { path: { botID: bot.id } } }),
      );
    },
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
    onSettled: () => setTogglingBotID(null),
  });

  const disableMutation = useMutation({
    mutationFn: (bot: Bot) => {
      setTogglingBotID(bot.id);
      return unwrap<BotDisableResp>(
        client.POST("/api/v1/bots/{botID}/disable", { params: { path: { botID: bot.id } } }),
      );
    },
    onSuccess: (resp) => {
      setConfirmDisableBot(null);
      syncBotCache(resp.bot);
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
      toast.success(liveCopy(() => formatBotDisableToast(resp)));
    },
    onError: (err) => {
      setConfirmDisableBot(null);
      toast.error(errorMessage(err));
    },
    onSettled: () => setTogglingBotID(null),
  });

  const requestDisableBot = async (bot: Bot) => {
    if (bot.ownerPlugin) {
      setTogglingBotID(bot.id);
      try {
        const detail = await queryClient.fetchQuery({
          ...pluginDetailQuery(bot.ownerPlugin),
          staleTime: 0,
        });
        const group = detail.automationGroups.find((g) => g.bot.id === bot.id);
        if (!group) {
          toast.error(pt("AutoImpactLoadError"));
          return;
        }
        if (group.referencingUserRuleCount > 0 || group.referencingChatCount > 0) {
          setImpactDisableBot({
            bot,
            referencingUserRuleCount: group.referencingUserRuleCount,
            referencingChatCount: group.referencingChatCount,
          });
          return;
        }
      } catch (err) {
        toast.error(errorMessage(err));
        return;
      } finally {
        setTogglingBotID(null);
      }
    }
    setConfirmDisableBot(bot);
  };

  const requestCopyBot = async (bot: Bot) => {
    if (!bot.ownerPlugin) return;
    setTogglingBotID(bot.id);
    try {
      const detail = await queryClient.fetchQuery({
        ...pluginDetailQuery(bot.ownerPlugin),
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
      const group = detail.automationGroups.find((g) => g.bot.id === bot.id);
      if (!group) {
        toast.error(pt("AutoImpactLoadError"));
        return;
      }
      if (group.bot.suspended || group.inCurrentManifest === false) {
        toast.error(pt("AutoNoCopySuspended"));
        return;
      }
      setDetachGroupTarget({ ownerPlugin: bot.ownerPlugin, botID: bot.id, group });
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setTogglingBotID(null);
    }
  };

  const handleModelChange = async (bot: Bot, nextModel: string) => {
    if (savingModelBotID === bot.id) return;
    setSavingModelBotID(bot.id);
    try {
      const updated = await unwrap<Bot>(
        client.PATCH("/api/v1/bots/{botID}", {
          params: { path: { botID: bot.id } },
          body: { model: nextModel },
        }),
      );
      syncBotCache(updated);
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      toast.success(liveCopy(() => formatMessage(workbenchText.botsModelUpdatedToast, { name: bot.name })));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSavingModelBotID(null);
    }
  };

  const selectStatus = (next: BotStatusFilter) => {
    void navigate({
      to: "/bots",
      search: compact({
        filter: next === "all" ? undefined : next,
        q: keyword.trim() || undefined,
      }),
      replace: true,
    });
  };

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="bots"
        mode="list"
        headerTitle={workbenchText.navBots}
        headerMore={[
          {
            label: outboxText.refresh,
            icon: RotateCw,
            disabled: botsQuery.isFetching,
            onClick: () => void botsQuery.refetch(),
          },
        ]}
        filterSections={
          <BotsFilterRail
            statusFilter={statusFilter}
            counts={counts}
            onSelectStatus={selectStatus}
          />
        }
      >
        <section aria-label={workbenchText.botsListAria} className="flex min-h-0 flex-1 flex-col overflow-hidden">
          <WorkbenchTableToolbar
            searchValue={keyword}
            onSearchChange={setKeyword}
            searchPlaceholder={workbenchText.botsSearchPlaceholder}
            searchAriaLabel={workbenchText.botsSearchAria}
            summary={formatMessage(workbenchText.botsSummaryCount, { count: filteredBots.length })}
            action={
              <WorkbenchToolbarNewButton
                label={botsText.newBotTitle}
                onClick={() => void navigate({ to: "/bots/new" })}
              />
            }
          />

          <div className="@container/table min-h-0 flex-1 overflow-y-auto overscroll-contain">
            <div
              role="row"
              className="sticky top-0 z-10 grid h-8 grid-cols-[minmax(0,1fr)_120px_136px] items-center gap-x-2 border-b border-border-subtle bg-sidebar/95 px-4 text-[11px] font-medium text-muted-foreground backdrop-blur-xs @[720px]/table:grid-cols-[200px_minmax(0,1fr)_172px_56px_112px_136px]"
            >
              <span>{workbenchText.botsColName}</span>
              <span className="hidden @[720px]/table:block">{workbenchText.botsColDescription}</span>
              <span className="hidden @[720px]/table:block">{workbenchText.botsColModel}</span>
              <span className="hidden text-right @[720px]/table:block">{workbenchText.botsColRules}</span>
              <span>{workbenchText.botsColStatus}</span>
              <span className="text-right">{workbenchText.botsColActions}</span>
            </div>

            {botsQuery.error ? (
              <div className="p-6">
                <LoadError resource="bots" error={botsQuery.error} onRetry={() => void botsQuery.refetch()} />
              </div>
            ) : botsQuery.isPending ? (
              <div className="grid gap-1.5 p-4">
                <Skeleton className="h-12" />
                <Skeleton className="h-12" />
                <Skeleton className="h-12" />
              </div>
            ) : filteredBots.length === 0 ? (
              <div className="py-12">
                <EmptyState
                  icon={<BotIcon />}
                  title={allBots.length === 0 ? workbenchText.botsEmptyNoneTitle : workbenchText.botsEmptyFilteredTitle}
                  description={
                    allBots.length === 0
                      ? workbenchText.botsEmptyNoneDesc
                      : workbenchText.botsEmptyFilteredDesc
                  }
                  action={
                    allBots.length === 0 ? (
                      <Button type="button" size="sm" onClick={() => void navigate({ to: "/bots/new" })}>
                        <Plus className="size-3.5" aria-hidden />
                        {botsText.newBotTitle}
                      </Button>
                    ) : undefined
                  }
                />
              </div>
            ) : (
              <div role="table" aria-label={workbenchText.botsTableAria} data-bots-table="">
                {filteredBots.map((bot) => {
                  const busy = togglingBotID === bot.id;
                  const suspended = Boolean(bot.suspended);
                  const ruleCount = bot.automationCount ?? 0;
                  return (
                    <div
                      key={bot.id}
                      role="row"
                      data-bot-row={bot.id}
                      className={cn(
                        "grid min-h-[48px] grid-cols-[minmax(0,1fr)_120px_136px] items-center gap-x-2 border-b border-border-subtle px-4 transition-colors hover:bg-hover/65 @[720px]/table:grid-cols-[200px_minmax(0,1fr)_172px_56px_112px_136px]",
                        (suspended || !bot.enabled) && "opacity-75",
                      )}
                    >
                      <button
                        type="button"
                        onClick={() => openBot(bot.id)}
                        className="col-span-1 grid min-h-[48px] min-w-0 grid-cols-1 items-center gap-x-2 py-1.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring @[720px]/table:col-span-2 @[720px]/table:grid-cols-[200px_minmax(0,1fr)]"
                      >
                        <span className="flex min-w-0 items-center gap-2.5 pr-2">
                          <BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="md" />
                          <span className="flex min-w-0 flex-col gap-0.5">
                            <span className="flex min-w-0 items-center gap-1.5">
                              <span className="truncate text-[13px] font-medium text-foreground">{bot.name}</span>
                              {suspended && (
                                <Badge tone="warning" className="gap-0.5 px-1.5 py-0 text-[10px] whitespace-nowrap">
                                  <PauseCircle className="size-2.5 shrink-0" aria-hidden />
                                  {workbenchText.botsStatusSuspended}
                                </Badge>
                              )}
                            </span>
                            {bot.ownerPlugin && (
                              <span className="inline-flex items-center gap-1 text-[11px] text-muted-foreground">
                                <Puzzle className="size-3 shrink-0" aria-hidden />
                                <span className="truncate font-mono">{bot.ownerPlugin}</span>
                              </span>
                            )}
                          </span>
                        </span>

                        <span className="hidden truncate pr-2 text-[12.5px] text-muted-foreground @[720px]/table:block">
                          {bot.description?.trim() ? formatPromptPlainText(bot.description.trim()) : "—"}
                        </span>
                      </button>

                      <div className="hidden min-w-0 @[720px]/table:block">
                        <ModelSelect
                          aria-label={formatMessage(workbenchText.botsModelLabel, { name: bot.name })}
                          emptyLabel={workbenchText.botsModelDefault}
                          value={bot.model ?? ""}
                          disabled={savingModelBotID === bot.id || suspended}
                          onChange={(nextModel) => void handleModelChange(bot, nextModel)}
                        />
                      </div>

                      <span className="hidden text-right text-[12.5px] text-muted-foreground tabular @[720px]/table:block">
                        {ruleCount}
                      </span>

                      <div className="flex items-center gap-2">
                        <Switch
                          checked={bot.enabled}
                          disabled={busy || suspended}
                          aria-label={formatMessage(bot.enabled ? workbenchText.botsDisableAria : workbenchText.botsEnableAria, { name: bot.name })}
                          onCheckedChange={(nextChecked) => {
                            if (nextChecked) {
                              enableMutation.mutate(bot);
                            } else {
                              void requestDisableBot(bot);
                            }
                          }}
                        />
                        <span
                          className={cn(
                            "text-xs whitespace-nowrap",
                            bot.enabled && !suspended ? "text-foreground" : "text-muted-foreground",
                          )}
                        >
                          {bot.enabled ? workbenchText.botsRailEnabled : workbenchText.botsRailDisabled}
                        </span>
                      </div>

                      <div className="flex items-center justify-end gap-1">
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          className="h-7 gap-1 px-2 text-xs whitespace-nowrap"
                          onClick={() => void navigate({ to: "/assistant", search: { botID: bot.id } })}
                        >
                          <MessageSquare className="size-3" aria-hidden />
                          {workbenchText.botsStartChat}
                        </Button>
                        {bot.ownerPlugin && (
                          <DropdownMenu>
                            <DropdownMenuTrigger asChild>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={formatMessage(pt("MoreActionsFor"), { name: bot.name })}
                              >
                                <MoreHorizontal className="size-3.5" aria-hidden />
                              </Button>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end" className="w-44">
                              <DropdownMenuItem
                                disabled={suspended || busy}
                                onSelect={() => void requestCopyBot(bot)}
                              >
                                <Copy /> {pt("Copy")}
                              </DropdownMenuItem>
                              <DropdownMenuItem
                                onSelect={() =>
                                  void navigate({
                                    to: "/settings/plugins/installed/$name",
                                    params: { name: bot.ownerPlugin! },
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
                })}
              </div>
            )}
          </div>
        </section>
      </AutomationWorkbenchLayout>

      <ConfirmDialog
        open={Boolean(confirmDisableBot)}
        onOpenChange={(open) => {
          if (!open) setConfirmDisableBot(null);
        }}
        title={confirmDisableBot ? formatMessage(workbenchText.botsDisableConfirmTitle, { name: confirmDisableBot.name }) : ""}
        description={workbenchText.botsDisableConfirmDesc}
        confirmLabel={workbenchText.botsDisableConfirmBtn}
        destructive
        onConfirm={() => {
          if (confirmDisableBot) {
            disableMutation.mutate(confirmDisableBot);
          }
        }}
      />

      <PluginDisableBotDialog
        group={
          impactDisableBot
            ? {
                bot: { name: impactDisableBot.bot.name },
                referencingUserRuleCount: impactDisableBot.referencingUserRuleCount,
                referencingChatCount: impactDisableBot.referencingChatCount,
              }
            : null
        }
        onClose={() => setImpactDisableBot(null)}
        onConfirm={async () => {
          if (!impactDisableBot) return;
          await disableMutation.mutateAsync(impactDisableBot.bot);
        }}
      />

      <PluginDetachBotDialog
        group={detachGroupTarget?.group ?? null}
        onClose={() => setDetachGroupTarget(null)}
        onForkWholePlugin={() => {
          if (detachGroupTarget) setForkPluginName(detachGroupTarget.ownerPlugin);
        }}
        onConfirm={async () => {
          if (!detachGroupTarget) return;
          const res = await unwrap<Schemas["http.BotDetachResp"]>(
            client.POST("/api/v1/bots/{botID}/detach", {
              params: { path: { botID: detachGroupTarget.botID } },
            }),
          );
          void queryClient.invalidateQueries({ queryKey: botKeys.all() });
          void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
          void queryClient.invalidateQueries({ queryKey: pluginKeys.detail(detachGroupTarget.ownerPlugin) });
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
