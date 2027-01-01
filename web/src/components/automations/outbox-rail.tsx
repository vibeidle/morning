import { AlertTriangle, CheckCircle2, Layers, Loader2, Pencil, XCircle } from "lucide-react";
import { RailItem, RailSection } from "@/components/automations/automation-shell";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { ChannelIcon } from "@/components/channel-icon";
import type { Bot, Channel } from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import type { OutboxStatusTab } from "@/lib/outbox";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

export function OutboxFilterRail({
  activeTab,
  counts,
  botID,
  authorKind,
  channelID,
  bots,
  channels,
  onSelectTab,
  onSelectSender,
  onSelectChannel,
}: {
  activeTab: OutboxStatusTab;
  counts?: {
    all: number;
    draft: number;
    failed: number;
    active: number;
    done: number;
    canceled: number;
  };
  botID: string;
  authorKind: string;
  channelID: string;
  bots: Bot[];
  channels: Channel[];
  onSelectTab: (tab: OutboxStatusTab) => void;
  onSelectSender: (next: { botID?: string; authorKind?: string }) => void;
  onSelectChannel: (nextChannelID: string) => void;
}) {
  useLocale();
  const isMeSelected = authorKind === "principal" && !botID;

  return (
    <>
      <RailSection title={workbenchText.navOutbox}>
        <RailItem
          label={workbenchText.outboxRailAll}
          icon={<Layers aria-hidden className="size-3.5" />}
          count={counts?.all}
          active={activeTab === "all"}
          onClick={() => onSelectTab("all")}
        />
        <RailItem
          label={workbenchText.outboxRailDraft}
          icon={<Pencil aria-hidden className="size-3.5" />}
          count={counts?.draft}
          countTone={counts && counts.draft > 0 ? "warning" : "plain"}
          active={activeTab === "draft"}
          onClick={() => onSelectTab("draft")}
        />
        <RailItem
          label={workbenchText.outboxRailFailed}
          icon={<AlertTriangle aria-hidden className="size-3.5" />}
          count={counts?.failed}
          countTone={counts && counts.failed > 0 ? "danger" : "plain"}
          active={activeTab === "failed"}
          onClick={() => onSelectTab("failed")}
        />
        <RailItem
          label={workbenchText.outboxRailActive}
          icon={<Loader2 aria-hidden className="size-3.5" />}
          count={counts?.active}
          active={activeTab === "active"}
          onClick={() => onSelectTab("active")}
        />
        <RailItem
          label={workbenchText.outboxRailDone}
          icon={<CheckCircle2 aria-hidden className="size-3.5" />}
          count={counts?.done}
          active={activeTab === "done"}
          onClick={() => onSelectTab("done")}
        />
        <RailItem
          label={workbenchText.outboxRailCanceled}
          icon={<XCircle aria-hidden className="size-3.5" />}
          count={counts?.canceled}
          active={activeTab === "canceled"}
          onClick={() => onSelectTab("canceled")}
        />
      </RailSection>

      <RailSection title={workbenchText.outboxRailSender}>
        {bots.map((bot) => {
          const active = botID === bot.id;
          return (
            <RailItem
              key={bot.id}
              label={bot.name}
              active={active}
              icon={<BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="xs" />}
              onClick={() =>
                onSelectSender(active ? { botID: undefined, authorKind: undefined } : { botID: bot.id, authorKind: undefined })
              }
            />
          );
        })}
        <RailItem
          label={workbenchText.outboxRailSenderMe}
          active={isMeSelected}
          icon={
            <span className="inline-flex size-4 items-center justify-center rounded-[5px] bg-primary text-[9.5px] font-semibold text-primary-foreground">
              {workbenchText.outboxRailSenderMeInitial}
            </span>
          }
          onClick={() =>
            onSelectSender(
              isMeSelected
                ? { botID: undefined, authorKind: undefined }
                : { botID: undefined, authorKind: "principal" },
            )
          }
        />
      </RailSection>

      {channels.length > 0 && (
        <RailSection title={workbenchText.outboxRailChannel}>
          {channels.map((ch) => {
            const active = channelID === ch.id;
            return (
              <RailItem
                key={ch.id}
                label={channelLabel(ch)}
                active={active}
                icon={<ChannelIcon type={ch.type} icon={ch.icon} size={15} tone="tinted" />}
                onClick={() => onSelectChannel(active ? "" : ch.id)}
              />
            );
          })}
        </RailSection>
      )}
    </>
  );
}
