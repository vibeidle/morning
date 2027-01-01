import { CheckCircle2, FileText, Layers, Loader2, XCircle } from "lucide-react";
import { RailItem, RailSection } from "@/components/automations/automation-shell";
import { BotAvatar } from "@/components/bots/bot-avatar";
import type { Bot } from "@/lib/api";
import type { RunsStatusFilter, RunsWorkbenchView } from "@/lib/runs";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

export function RunsFilterRail({
  statusFilter,
  view,
  botID,
  bots,
  counts,
  onSelectStatus,
  onSelectView,
  onSelectBot,
}: {
  statusFilter: RunsStatusFilter;
  view: RunsWorkbenchView;
  botID: string;
  bots: Bot[];
  counts?: { all: number; active: number; failed: number; done: number };
  onSelectStatus: (next: RunsStatusFilter) => void;
  onSelectView: (next: RunsWorkbenchView) => void;
  onSelectBot: (nextBotID: string) => void;
}) {
  useLocale();
  return (
    <>
      <RailSection title={workbenchText.runsRailSectionStatus}>
        <RailItem
          label={workbenchText.runsRailAll}
          active={statusFilter === "all"}
          count={counts?.all}
          icon={<Layers className="size-3.5" aria-hidden />}
          onClick={() => onSelectStatus("all")}
        />
        <RailItem
          label={workbenchText.runsRailActive}
          active={statusFilter === "active"}
          count={counts?.active}
          icon={<Loader2 className="size-3.5" aria-hidden />}
          onClick={() => onSelectStatus("active")}
        />
        <RailItem
          label={workbenchText.runsRailFailed}
          active={statusFilter === "failed"}
          count={counts?.failed}
          countTone={(counts?.failed ?? 0) > 0 ? "danger" : "plain"}
          icon={<XCircle className="size-3.5" aria-hidden />}
          onClick={() => onSelectStatus("failed")}
        />
        <RailItem
          label={workbenchText.runsRailDone}
          active={statusFilter === "done"}
          count={counts?.done}
          icon={<CheckCircle2 className="size-3.5" aria-hidden />}
          onClick={() => onSelectStatus("done")}
        />
      </RailSection>

      <RailSection title={workbenchText.runsRailSectionOutput}>
        <RailItem
          label={workbenchText.runsRailReports}
          active={view === "reports"}
          icon={<FileText className="size-3.5" aria-hidden />}
          onClick={() => onSelectView(view === "reports" ? "all" : "reports")}
        />
      </RailSection>

      {(bots.length > 0 || botID) && (
        <RailSection title={workbenchText.runsRailSectionOwner}>
          {bots.map((bot) => (
            <RailItem
              key={bot.id}
              label={bot.name}
              active={botID === bot.id}
              icon={<BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="xs" />}
              onClick={() => onSelectBot(botID === bot.id ? "" : bot.id)}
            />
          ))}
        </RailSection>
      )}
    </>
  );
}
