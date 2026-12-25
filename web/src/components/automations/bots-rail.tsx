import { CheckCircle2, CircleOff, Layers } from "lucide-react";
import { RailItem, RailSection } from "@/components/automations/automation-shell";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

export type BotStatusFilter = "all" | "enabled" | "disabled";

export function resolveBotStatusFilter(value?: string): BotStatusFilter {
  if (value === "enabled" || value === "disabled") return value;
  return "all";
}

export function BotsFilterRail({
  statusFilter,
  counts,
  onSelectStatus,
}: {
  statusFilter: BotStatusFilter;
  counts?: { all: number; enabled: number; disabled: number };
  onSelectStatus: (next: BotStatusFilter) => void;
}) {
  useLocale();
  return (
    <RailSection title={workbenchText.botsRailSectionStatus}>
      <RailItem
        label={workbenchText.botsRailAll}
        icon={<Layers className="size-[15px]" aria-hidden />}
        active={statusFilter === "all"}
        count={counts?.all}
        onClick={() => onSelectStatus("all")}
      />
      <RailItem
        label={workbenchText.botsRailEnabled}
        icon={<CheckCircle2 className="size-[15px]" aria-hidden />}
        active={statusFilter === "enabled"}
        count={counts?.enabled}
        onClick={() => onSelectStatus("enabled")}
      />
      <RailItem
        label={workbenchText.botsRailDisabled}
        icon={<CircleOff className="size-[15px]" aria-hidden />}
        active={statusFilter === "disabled"}
        count={counts?.disabled}
        onClick={() => onSelectStatus("disabled")}
      />
    </RailSection>
  );
}
