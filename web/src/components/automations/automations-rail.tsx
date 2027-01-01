import { CalendarClock, CircleOff, Clock, Layers, MessageSquareReply, Pencil, Puzzle, Shield, ShieldAlert, ShieldCheck, Wrench } from "lucide-react";
import { RailItem, RailSection } from "@/components/automations/automation-shell";
import { BotAvatar } from "@/components/bots/bot-avatar";
import type { Bot } from "@/lib/api";
import type { PermissionModeFilter, RuleFilter, RuleSourceFilter } from "@/lib/automations";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

export function AutomationsFilterRail({
  filter,
  sourceFilter = "all",
  permissionFilter,
  botFilter,
  bots,
  counts,
  onSelectFilter,
  onSelectSource,
  onSelectPermission,
  onSelectBot,
}: {
  filter: RuleFilter;
  sourceFilter?: RuleSourceFilter;
  permissionFilter: PermissionModeFilter;
  botFilter: string;
  bots: Bot[];
  counts?: {
    all: number;
    reactive: number;
    scheduled: number;
    once: number;
    inactive: number;
    hasScheduleError?: boolean;
    readOnly: number;
    standard: number;
    fullAccess: number;
    sourcePlugin?: number;
    sourceCustom?: number;
  };
  onSelectFilter: (next: RuleFilter) => void;
  onSelectSource?: (next: RuleSourceFilter) => void;
  onSelectPermission: (next: PermissionModeFilter) => void;
  onSelectBot: (next: string) => void;
}) {
  useLocale();
  return (
    <>
      <RailSection title={workbenchText.rulesRailSectionRule}>
        <RailItem
          label={workbenchText.rulesRailAll}
          active={filter === "all"}
          count={counts?.all}
          icon={<Layers className="size-3.5" aria-hidden />}
          onClick={() => onSelectFilter("all")}
        />
        <RailItem
          label={workbenchText.rulesRailTrigger}
          active={filter === "reactive"}
          count={counts?.reactive}
          icon={<MessageSquareReply className="size-3.5" aria-hidden />}
          onClick={() => onSelectFilter("reactive")}
        />
        <RailItem
          label={workbenchText.rulesRailSchedule}
          active={filter === "scheduled"}
          count={counts?.scheduled}
          icon={<CalendarClock className="size-3.5" aria-hidden />}
          onClick={() => onSelectFilter("scheduled")}
        />
        <RailItem
          label={workbenchText.rulesRailOnce}
          active={filter === "once"}
          count={counts?.once}
          icon={<Clock className="size-3.5" aria-hidden />}
          onClick={() => onSelectFilter("once")}
        />
        <RailItem
          label={workbenchText.rulesRailInactive}
          active={filter === "inactive"}
          count={counts?.inactive}
          icon={<CircleOff className="size-3.5" aria-hidden />}
          onClick={() => onSelectFilter("inactive")}
        />
      </RailSection>

      {onSelectSource && (
        <RailSection title={workbenchText.rulesRailSectionSource}>
          <RailItem
            label={workbenchText.rulesRailSourceAll}
            active={sourceFilter === "all"}
            count={counts?.all}
            icon={<Layers className="size-3.5" aria-hidden />}
            onClick={() => onSelectSource("all")}
          />
          <RailItem
            label={workbenchText.rulesRailSourcePlugin}
            active={sourceFilter === "plugin"}
            count={counts?.sourcePlugin}
            icon={<Puzzle className="size-3.5" aria-hidden />}
            onClick={() => onSelectSource(sourceFilter === "plugin" ? "all" : "plugin")}
          />
          <RailItem
            label={workbenchText.rulesRailSourceCustom}
            active={sourceFilter === "custom"}
            count={counts?.sourceCustom}
            icon={<Pencil className="size-3.5" aria-hidden />}
            onClick={() => onSelectSource(sourceFilter === "custom" ? "all" : "custom")}
          />
        </RailSection>
      )}

      <RailSection title={workbenchText.rulesRailSectionPerm}>
        <RailItem
          label={workbenchText.permReadOnly}
          active={permissionFilter === "read_only"}
          count={counts?.readOnly}
          icon={<Shield className="size-3.5" aria-hidden />}
          onClick={() => onSelectPermission(permissionFilter === "read_only" ? "" : "read_only")}
        />
        <RailItem
          label={workbenchText.permStandard}
          active={permissionFilter === "standard"}
          count={counts?.standard}
          icon={<ShieldCheck className="size-3.5" aria-hidden />}
          onClick={() => onSelectPermission(permissionFilter === "standard" ? "" : "standard")}
        />
        <RailItem
          label={workbenchText.permFullAccess}
          active={permissionFilter === "full_access"}
          count={counts?.fullAccess}
          icon={<ShieldAlert className="size-3.5" aria-hidden />}
          onClick={() => onSelectPermission(permissionFilter === "full_access" ? "" : "full_access")}
        />
      </RailSection>

      <RailSection title={workbenchText.rulesRailSectionOwner}>
        <RailItem
          label={workbenchText.rulesStandalone}
          active={botFilter === "__standalone__"}
          icon={<Wrench className="size-3.5" aria-hidden />}
          onClick={() => onSelectBot(botFilter === "__standalone__" ? "" : "__standalone__")}
        />
        {bots.map((bot) => (
          <RailItem
            key={bot.id}
            label={bot.name}
            active={botFilter === bot.id}
            icon={<BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="xs" />}
            onClick={() => onSelectBot(botFilter === bot.id ? "" : bot.id)}
          />
        ))}
      </RailSection>
    </>
  );
}
