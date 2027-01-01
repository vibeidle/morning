import {
  AlertTriangle,
  CalendarClock,
  CheckCircle2,
  HelpCircle,
  Inbox,
  Layers,
  Send,
  ShieldAlert,
  X,
} from "lucide-react";
import { RailItem, RailSection } from "@/components/automations/automation-shell";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { holdReasonLabels } from "@/components/common";
import type { Bot } from "@/lib/api";
import type { AttentionBucket, AttentionItem } from "@/lib/attention";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

export const ATTENTION_ALL_GROUP_ORDER = ["outbox", "action", "question", "attention"] as const;

/**
 * orderAttentionForView returns items in their visible display order:
 * in the "all" view, items are stably grouped by bucket (outbox → action → question → attention);
 * all other buckets preserve server order.
 */
export function orderAttentionForView(items: AttentionItem[], bucket: AttentionBucket): AttentionItem[] {
  if (bucket !== "all") return items;
  const groups = new Map<string, AttentionItem[]>();
  for (const key of ATTENTION_ALL_GROUP_ORDER) {
    groups.set(key, []);
  }
  const rest: AttentionItem[] = [];
  for (const item of items) {
    const target = groups.get(item.bucket);
    if (target) target.push(item);
    else rest.push(item);
  }
  const ordered: AttentionItem[] = [];
  for (const key of ATTENTION_ALL_GROUP_ORDER) {
    ordered.push(...(groups.get(key) ?? []));
  }
  if (rest.length > 0) ordered.push(...rest);
  return ordered;
}

const VALID_BUCKETS = new Set<AttentionBucket>([
  "all",
  "outbox",
  "action",
  "question",
  "attention",
  "resolved",
]);

export function resolveAttentionBucket(bucketParam?: string): AttentionBucket {
  if (bucketParam && VALID_BUCKETS.has(bucketParam as AttentionBucket)) {
    return bucketParam as AttentionBucket;
  }
  return "all";
}

export function itemKindMeta(item: AttentionItem): {
  label: string;
  icon: typeof Send;
  tone: "neutral" | "warning" | "danger" | "primary" | "success";
  iconClass: string;
} {
  if (item.kind === "outbox" || item.kind === "outbox_draft" || item.kind === "outbox_attention") {
    if (item.kind === "outbox_attention" || item.bucket === "attention") {
      return { label: workbenchText.attentionKindOutboxException, icon: AlertTriangle, tone: "danger", iconClass: "text-destructive" };
    }
    if (item.status === "failed") {
      return { label: workbenchText.attentionKindOutboxFailed, icon: AlertTriangle, tone: "danger", iconClass: "text-destructive" };
    }
    if (item.status === "partial") {
      return { label: workbenchText.attentionKindOutboxPartial, icon: AlertTriangle, tone: "warning", iconClass: "text-warning" };
    }
    if (item.status === "done") {
      return { label: workbenchText.attentionKindOutboxDone, icon: CheckCircle2, tone: "success", iconClass: "text-success" };
    }
    if (item.status === "canceled" || item.status === "discarded" || item.status === "superseded") {
      return { label: workbenchText.attentionKindOutboxCanceled, icon: X, tone: "neutral", iconClass: "text-muted-foreground" };
    }
    if (item.bucket === "outbox" || item.status === "draft" || item.kind === "outbox_draft") {
      return { label: workbenchText.attentionKindOutboxDraft, icon: Send, tone: "primary", iconClass: "text-primary" };
    }
    if (item.status === "scheduled") {
      return { label: workbenchText.attentionKindOutboxScheduled, icon: CalendarClock, tone: "primary", iconClass: "text-primary" };
    }
    if (item.status === "pending" || item.status === "running") {
      return { label: workbenchText.attentionKindOutboxSending, icon: Send, tone: "warning", iconClass: "text-warning" };
    }
    return { label: workbenchText.attentionKindResolved, icon: CheckCircle2, tone: "neutral", iconClass: "text-muted-foreground" };
  }
  if (item.bucket === "resolved" || item.kind === "action_resolved") {
    switch (item.status) {
      case "succeeded":
        return { label: workbenchText.attentionKindExecuted, icon: CheckCircle2, tone: "success", iconClass: "text-success" };
      case "rejected":
        return { label: workbenchText.attentionKindRejected, icon: X, tone: "neutral", iconClass: "text-muted-foreground" };
      case "expired":
        return { label: workbenchText.attentionKindExpired, icon: AlertTriangle, tone: "warning", iconClass: "text-warning" };
      case "canceled":
        return { label: workbenchText.attentionKindOutboxCanceled, icon: X, tone: "neutral", iconClass: "text-muted-foreground" };
      case "failed":
        return { label: workbenchText.attentionKindActionFailed, icon: AlertTriangle, tone: "danger", iconClass: "text-destructive" };
      case "resolved":
        return { label: workbenchText.attentionKindVerified, icon: CheckCircle2, tone: "neutral", iconClass: "text-muted-foreground" };
      default:
        return { label: workbenchText.attentionKindResolved, icon: CheckCircle2, tone: "neutral", iconClass: "text-muted-foreground" };
    }
  }
  switch (item.kind) {
    case "pending_action":
      return { label: workbenchText.attentionKindActionApproval, icon: ShieldAlert, tone: "warning", iconClass: "text-warning" };
    case "action_uncertain":
      return { label: workbenchText.attentionKindActionUncertain, icon: AlertTriangle, tone: "danger", iconClass: "text-destructive" };
    case "chat_approval":
      return { label: workbenchText.attentionKindChatApproval, icon: ShieldAlert, tone: "warning", iconClass: "text-warning" };
    case "chat_question":
      return { label: workbenchText.attentionKindWaitingReply, icon: HelpCircle, tone: "primary", iconClass: "text-primary" };
    case "automation_expired_once":
      return { label: workbenchText.attentionKindScheduleExpired, icon: AlertTriangle, tone: "warning", iconClass: "text-warning" };
    default:
      return { label: workbenchText.navAttention, icon: Inbox, tone: "neutral", iconClass: "text-muted-foreground" };
  }
}

export function itemTargetSummary(item: AttentionItem): string {
  const target = item.targets?.[0] ?? item.outbox?.targets?.[0];
  if (target) {
    const ch = target.channelName || target.channelID || "";
    const sess = target.sessionName || target.sessionID || "";
    const label = [ch, sess].filter(Boolean).join(" · ");
    const total = item.targets?.length ?? item.outbox?.targets?.length ?? item.outbox?.totalCount ?? 1;
    return total > 1 ? formatMessage(workbenchText.attentionTargetMulti, { label, total }) : label;
  }
  if (item.summary) return item.summary;
  if (item.automationName) return item.automationName;
  return "";
}

export function itemReasonSummary(item: AttentionItem): string {
  const hold = item.outbox?.holdReason;
  if (hold) {
    switch (hold) {
      case "policy_draft":
        return workbenchText.attentionReasonStandardDraft;
      case "approval_required":
        return workbenchText.attentionReasonConfirm;
      case "not_authorized":
        return workbenchText.attentionReasonChannelBlocked;
      case "needs_selection":
        return workbenchText.attentionReasonChooseCandidate;
      default:
        return holdReasonLabels[hold] ?? hold;
    }
  }
  if (item.kind === "pending_action") {
    return workbenchText.attentionReasonControlledAction;
  }
  if (item.kind === "action_uncertain") {
    return workbenchText.attentionReasonUncertainAction;
  }
  if (item.kind === "chat_approval") {
    return workbenchText.attentionReasonChatApproval;
  }
  if (item.kind === "chat_question") {
    return workbenchText.attentionReasonChatQuestion;
  }
  if (item.kind === "automation_expired_once") {
    return workbenchText.attentionReasonExpiredOnce;
  }
  return itemKindMeta(item).label;
}

export function AttentionFilterRail({
  bucket,
  botID,
  bots,
  counts,
  truncated = false,
  onSelectBucket,
  onSelectBot,
}: {
  bucket: AttentionBucket;
  botID: string;
  bots: Bot[];
  counts?: {
    all?: number;
    outbox?: number;
    action?: number;
    question?: number;
    attention?: number;
  };
  truncated?: boolean;
  onSelectBucket: (next: AttentionBucket) => void;
  onSelectBot: (nextBotID: string) => void;
}) {
  useLocale();
  const allCount = counts?.all ?? 0;
  const allCountDisplay = counts
    ? truncated || allCount >= 500
      ? "500+"
      : allCount
    : undefined;

  return (
    <>
      <RailSection title={workbenchText.attentionRailSectionType}>
        <RailItem
          label={workbenchText.attentionRailAllPending}
          active={bucket === "all"}
          count={allCountDisplay}
          countTone={(counts?.all ?? 0) > 0 ? "warning" : "plain"}
          icon={<Layers className="size-3.5" aria-hidden />}
          onClick={() => onSelectBucket("all")}
        />
        <RailItem
          label={workbenchText.attentionRailDrafts}
          active={bucket === "outbox"}
          count={counts?.outbox}
          countTone={(counts?.outbox ?? 0) > 0 ? "warning" : "plain"}
          icon={<Send className="size-3.5" aria-hidden />}
          onClick={() => onSelectBucket("outbox")}
        />
        <RailItem
          label={workbenchText.attentionRailActions}
          active={bucket === "action"}
          count={counts?.action}
          countTone={(counts?.action ?? 0) > 0 ? "warning" : "plain"}
          icon={<ShieldAlert className="size-3.5" aria-hidden />}
          onClick={() => onSelectBucket("action")}
        />
        <RailItem
          label={workbenchText.attentionRailQuestions}
          active={bucket === "question"}
          count={counts?.question}
          icon={<HelpCircle className="size-3.5" aria-hidden />}
          onClick={() => onSelectBucket("question")}
        />
        <RailItem
          label={workbenchText.attentionRailAttention}
          active={bucket === "attention"}
          count={counts?.attention}
          countTone={(counts?.attention ?? 0) > 0 ? "danger" : "plain"}
          icon={<AlertTriangle className="size-3.5" aria-hidden />}
          onClick={() => onSelectBucket("attention")}
        />
      </RailSection>

      <RailSection title={workbenchText.attentionRailSectionHistory}>
        <RailItem
          label={workbenchText.attentionRailResolved}
          active={bucket === "resolved"}
          icon={<CheckCircle2 className="size-3.5" aria-hidden />}
          onClick={() => onSelectBucket("resolved")}
        />
      </RailSection>

      {(bots.length > 0 || botID) && (
        <RailSection title={workbenchText.attentionRailSectionOwner}>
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
