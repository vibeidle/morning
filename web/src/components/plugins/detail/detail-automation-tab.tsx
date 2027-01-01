import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ChevronRight, Code2, Sparkles, Wrench } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { PluginBotAvatar } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { client, errorMessage, unwrap } from "@/lib/api";
import type { PluginDetail } from "@/lib/plugin-helpers";
import { pluginKeys } from "@/lib/plugins";
import { formatSchedule } from "@/lib/schedule";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";

type BotGroup = PluginDetail["automationGroups"][number];
type RuleSummary = PluginDetail["standaloneRules"][number];

function triggerSummary(rule: RuleSummary): string {
  if (rule.trigger === "event" && rule.events?.length) {
    return rule.events.join("、");
  }
  return formatSchedule({
    trigger: rule.trigger as "manual" | "cron" | "interval" | "message" | "event" | "once",
    cron: rule.cron,
    everySeconds: rule.everySeconds,
    messageFilters: [],
  });
}

function actionIcon(kind: string | undefined) {
  if (kind === "script") return Code2;
  if (kind === "tool") return Wrench;
  return Sparkles;
}

function actionKindLabel(kind: string | undefined): string {
  if (kind === "script") return pt("AutoActionScript");
  if (kind === "tool") return pt("AutoActionTool");
  return pt("AutoActionAgent");
}

function copyBlockReason(detail: PluginDetail, suspended?: boolean): string {
  if (detail.loadError) return pt("AutoNoCopyLoadError");
  if (detail.approvalRequired) return pt("AutoNoCopyPending");
  if (!detail.enabled) return pt("AutoNoCopyDisabled");
  if (suspended) return pt("AutoNoCopySuspended");
  return "";
}

export function DetailAutomationTab({
  detail,
  onCopyBotGroup,
  onCopyStandaloneRule,
  onRequestDisableBotGroup,
}: {
  detail: PluginDetail;
  onCopyBotGroup: (group: BotGroup) => void;
  onCopyStandaloneRule: (rule: RuleSummary) => void;
  onRequestDisableBotGroup: (group: BotGroup) => void;
}) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [busyID, setBusyID] = useState("");

  const toggleBotGroup = async (group: BotGroup) => {
    if (busyID || group.bot.suspended) return;
    if (group.bot.enabled && (group.referencingUserRuleCount > 0 || group.referencingChatCount > 0)) {
      onRequestDisableBotGroup(group);
      return;
    }
    setBusyID(group.bot.id);
    try {
      if (group.bot.enabled) {
        await unwrap(client.POST("/api/v1/bots/{botID}/disable", { params: { path: { botID: group.bot.id } } }));
      } else {
        await unwrap(client.POST("/api/v1/bots/{botID}/enable", { params: { path: { botID: group.bot.id } } }));
      }
      await queryClient.invalidateQueries({ queryKey: pluginKeys.detail(detail.name) });
      toast.success(
        formatMessage(pt(group.bot.enabled ? "AutoBotDisabledToast" : "AutoBotEnabledToast"), {
          name: group.bot.name,
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyID("");
    }
  };

  const toggleStandaloneRule = async (rule: RuleSummary) => {
    if (busyID || rule.suspended) return;
    setBusyID(rule.id);
    const nextEnabled = !rule.enabled;
    try {
      await unwrap(
        client.PUT("/api/v1/automations/{automationID}", {
          params: { path: { automationID: rule.id } },
          body: { enabled: nextEnabled },
        }),
      );
      await queryClient.invalidateQueries({ queryKey: pluginKeys.detail(detail.name) });
      toast.success(
        formatMessage(pt(nextEnabled ? "AutoRuleEnabledToast" : "AutoRuleDisabledToast"), {
          name: rule.name,
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyID("");
    }
  };

  return (
    <div className="grid max-w-[960px] gap-7">
      {detail.automationGroups.length > 0 && (
        <section className="grid gap-2.5">
          <h2 className="text-sm font-semibold text-foreground">{pt("AutoBotsTitle")}</h2>
          <div className="grid gap-3">
            {detail.automationGroups.map((group) => {
              const bot = group.bot;
              const notInManifest = group.inCurrentManifest === false;
              const suspended = Boolean(bot.suspended) || notInManifest;
              const live = bot.enabled && !suspended;
              const blockTip = copyBlockReason(detail, suspended);
              const statusText = suspended
                ? `${pt("AutoStatusSuspended")} · ${notInManifest ? pt("AutoSuspendedNotInManifest") : detail.enabled ? pt("AutoNoCopySuspended") : pt("AutoNoCopyDisabled")}`
                : !bot.enabled
                  ? pt("AutoStatusDisabled")
                  : group.totalRuleCount > 0
                    ? formatMessage(pt("AutoStatusEnabledRules"), {
                        enabled: group.enabledRuleCount,
                        total: group.totalRuleCount,
                      })
                    : pt("AutoStatusEnabled");

              return (
                <div key={bot.id} className="overflow-hidden rounded-card border border-border bg-card">
                  <div className="flex flex-wrap items-center gap-3.5 px-4 py-3">
                    <div className={cn("flex min-w-[200px] flex-1 items-center gap-3", !live && "opacity-65")}>
                      <PluginBotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!live} />
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-2">
                          <span className="truncate text-sm font-semibold text-foreground">{bot.name}</span>
                          {suspended && (
                            <Badge tone="warning" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                              {pt("AutoStatusSuspended")}
                            </Badge>
                          )}
                        </div>
                        <div className="text-xs text-muted-foreground">{statusText}</div>
                      </div>
                    </div>

                    <div className="flex shrink-0 items-center gap-3.5">
                      <button
                        type="button"
                        onClick={() =>
                          void navigate({
                            to: "/bots/$botID",
                            params: { botID: bot.id },
                            search: {},
                          })
                        }
                        className="inline-flex h-7 items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                      >
                        <span>{pt("ManageInAutomations")}</span>
                        <ChevronRight className="size-3" aria-hidden />
                      </button>

                      <Button
                        size="sm"
                        variant="outline"
                        disabled={Boolean(blockTip)}
                        title={blockTip || undefined}
                        onClick={() => onCopyBotGroup(group)}
                      >
                        {pt("Copy")}
                      </Button>

                      <Switch
                        checked={bot.enabled}
                        disabled={suspended || busyID === bot.id}
                        aria-label={formatMessage(pt("AutoEnableBotLabel"), { name: bot.name })}
                        onCheckedChange={() => void toggleBotGroup(group)}
                      />
                    </div>
                  </div>

                  {group.rules.length > 0 && (
                    <div className="border-t border-border-subtle px-2 py-1">
                      {group.rules.map((rule) => {
                        const ruleIdle = !live || !rule.enabled || Boolean(rule.suspended);
                        const stateLabel = rule.suspended
                          ? pt("AutoStatusSuspended")
                          : rule.enabled
                            ? ""
                            : pt("AutoRuleOff");
                        return (
                          <button
                            key={rule.id}
                            type="button"
                            onClick={() =>
                              void navigate({
                                to: "/automations/$automationID",
                                params: { automationID: rule.id },
                                search: {},
                              })
                            }
                            className="flex min-h-8 w-full items-center gap-3 rounded-control py-1 pr-2 pl-[54px] text-left text-sm transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
                          >
                            <span
                              className={cn(
                                "w-[132px] shrink-0 truncate",
                                ruleIdle ? "text-muted-foreground" : "text-foreground",
                              )}
                            >
                              {rule.name}
                            </span>
                            <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
                              {triggerSummary(rule)}
                            </span>
                            {stateLabel && (
                              <span className="shrink-0 text-xs text-muted-foreground">{stateLabel}</span>
                            )}
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </section>
      )}

      {detail.standaloneRules.length > 0 && (
        <section className="grid gap-2.5">
          <h2 className="text-sm font-semibold text-foreground">{pt("AutoStandaloneTitle")}</h2>
          <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
            {detail.standaloneRules.map((rule) => {
              const Icon = actionIcon(rule.actionKind);
              const notInManifest = rule.inCurrentManifest === false;
              const suspended = Boolean(rule.suspended) || notInManifest;
              const dimmed = suspended || !rule.enabled;
              const blockTip = copyBlockReason(detail, suspended);

              return (
                <div key={rule.id} className="flex flex-wrap items-center gap-3.5 px-4 py-3">
                  <span
                    title={actionKindLabel(rule.actionKind)}
                    className={cn(
                      "inline-flex size-8 shrink-0 items-center justify-center rounded-card bg-muted text-muted-foreground",
                      dimmed && "opacity-65",
                    )}
                  >
                    <Icon className="size-4" aria-hidden />
                  </span>

                  <div className={cn("min-w-[200px] flex-1", dimmed && "opacity-65")}>
                    <div className="flex items-center gap-2">
                      <button
                        type="button"
                        onClick={() =>
                          void navigate({
                            to: "/automations/$automationID",
                            params: { automationID: rule.id },
                            search: {},
                          })
                        }
                        className="truncate text-sm font-medium text-foreground hover:underline underline-offset-3"
                      >
                        {rule.name}
                      </button>
                      {suspended && (
                        <Badge tone="warning" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          {pt("AutoStatusSuspended")}
                        </Badge>
                      )}
                    </div>
                    <div className="truncate text-xs text-muted-foreground">{triggerSummary(rule)}</div>
                  </div>

                  <div className="flex shrink-0 items-center gap-3.5">
                    <button
                      type="button"
                      onClick={() =>
                        void navigate({
                          to: "/automations/$automationID",
                          params: { automationID: rule.id },
                          search: {},
                        })
                      }
                      className="inline-flex h-7 items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                    >
                      <span>{pt("ManageInAutomations")}</span>
                      <ChevronRight className="size-3" aria-hidden />
                    </button>

                    <Button
                      size="sm"
                      variant="outline"
                      disabled={Boolean(blockTip)}
                      title={blockTip || undefined}
                      onClick={() => onCopyStandaloneRule(rule)}
                    >
                      {pt("Copy")}
                    </Button>

                    <Switch
                      checked={rule.enabled}
                      disabled={suspended || busyID === rule.id}
                      aria-label={formatMessage(pt("AutoEnableRuleLabel"), { name: rule.name })}
                      onCheckedChange={() => void toggleStandaloneRule(rule)}
                    />
                  </div>
                </div>
              );
            })}
          </div>
        </section>
      )}
    </div>
  );
}
