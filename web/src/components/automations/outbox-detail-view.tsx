import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ArrowUpRight,
  Ban,
  CalendarClock,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Copy,
  FileText,
  Image as ImageIcon,
  Loader2,
  Paperclip,
  Pencil,
  Plus,
  Quote,
  RefreshCw,
  RotateCw,
  Send,
  Trash2,
  X,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { toast } from "sonner";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { ChannelIcon } from "@/components/channel-icon";
import { authorKindLabels, StatusBadge } from "@/components/common";
import { SourceScope } from "@/components/source-scope";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Checkbox, Field, Input, Textarea } from "@/components/ui/form";
import { altKeyLabel, modShortcut } from "@/lib/platform";
import {
  client,
  errorMessage,
  unwrap,
  type Channel,
  type OutboxTargetDetail,
  type OutboxTask,
  type Schemas,
} from "@/lib/api";
import { attentionKeys } from "@/lib/attention";
import { botInitials } from "@/lib/bots";
import { channelKeys } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { outboxKeys } from "@/lib/outbox";
import {
  cloneContentItem,
  contentItemsText,
  contentsEqual,
  hasSingleTargetOnlyFeatures,
  mergeCandidates,
  normalizeContentsForSave,
  useOutboxDraftSession,
  type OutboxCandidate,
  type OutboxContentItem,
  type OutboxDraftAttachment,
  type OutboxDraftSnapshot,
} from "@/lib/outbox-draft-session";
import { isActiveStatus } from "@/lib/runs";
import { cn, formatDateTime, formatRelative, fromLocalInput, toLocalInput } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { outboxText } from "@/locales/outbox";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

export type { OutboxContentItem };

type OutboxResolveResp = Schemas["http.OutboxResolveResp"];
type MessageContextResp = Schemas["http.MessageContextResp"];
type ContextMessage = Schemas["http.MessageResp"];

export const terminalOutboxStatuses = ["done", "failed", "partial", "canceled"];

export function outboxProgress(task: OutboxTask): string {
  return formatMessage(outboxText.targetCounts, {
    succeeded: task.doneCount ?? 0,
    failed: task.failedCount ?? 0,
    canceled: task.canceledCount ?? 0,
    total: task.totalCount ?? 0,
  });
}

export function outboxTaskName(task: OutboxTask): string {
  return task.name?.trim() || shared.sendToSessions(task.totalCount ?? 0);
}

/** Exact holdReason copy specified in SPEC §5.5.2. */
export function outboxHoldReasonText(reason?: string): string {
  switch (reason) {
    case "policy_draft":
      return workbenchText.attentionReasonStandardDraft;
    case "approval_required":
      return workbenchText.attentionReasonConfirm;
    case "not_authorized":
      return workbenchText.attentionReasonChannelBlocked;
    case "needs_selection":
      return workbenchText.attentionReasonChooseCandidate;
    default:
      return "";
  }
}

export type OutboxSenderAttribution = {
  bot?: Pick<Schemas["http.BotResp"], "id" | "name" | "ownerPlugin"> &
    Partial<Pick<Schemas["http.BotResp"], "avatar" | "enabled">>;
  automation?: Pick<Schemas["http.AutomationResp"], "id" | "name" | "ownerPlugin">;
};

export function outboxSenderDisplay(
  task: OutboxTask,
  attribution?: OutboxSenderAttribution,
): {
  name: string;
  botID?: string;
  botAvatar?: string;
  botDisabled?: boolean;
  botName?: string;
  ruleName?: string;
  ruleOwnerPlugin?: string;
  botOwnerPlugin?: string;
  pluginBadge?: string;
  ruleNote?: string;
  initial: string;
  avatarClass: string;
  modeNote: string;
} {
  const botOwnerPlugin = attribution?.bot?.ownerPlugin?.trim() || undefined;
  const botID = task.botID?.trim() || attribution?.bot?.id?.trim() || undefined;
  const botAvatar = attribution?.bot?.avatar?.trim() || undefined;
  const botDisabled = attribution?.bot?.enabled === false;
  const ruleOwnerPlugin = attribution?.automation?.ownerPlugin?.trim() || undefined;
  const ruleName = attribution?.automation?.name?.trim() || undefined;

  if (task.authorKind === "principal") {
    const isMulti = (task.totalCount ?? task.targets?.length ?? 0) > 1;
    return {
      name: workbenchText.outboxSenderMe,
      initial: workbenchText.outboxRailSenderMeInitial,
      avatarClass: "bg-primary text-primary-foreground",
      modeNote:
        task.status === "scheduled"
          ? workbenchText.outboxSenderModeScheduled
          : isMulti
            ? workbenchText.outboxSenderModeBroadcast
            : workbenchText.outboxSenderModeManual,
    };
  }
  if (task.authorKind === "run") {
    const botName = task.botName?.trim() || attribution?.bot?.name?.trim() || undefined;
    const name = botName || ruleName || workbenchText.outboxSenderRule;
    const pluginBadge = botName ? botOwnerPlugin || ruleOwnerPlugin : ruleOwnerPlugin;
    const ruleNote = botName && ruleName ? ruleName : undefined;
    return {
      name,
      botID,
      botAvatar,
      botDisabled,
      botName,
      ruleName,
      ruleOwnerPlugin,
      botOwnerPlugin,
      pluginBadge,
      ruleNote,
      initial: botInitials(name),
      avatarClass: "bg-muted text-foreground",
      modeNote:
        task.status === "draft"
          ? workbenchText.outboxSenderModeDraft
          : task.approvedAt || task.approvedBy
            ? workbenchText.outboxSenderModeDraftConfirmed
            : workbenchText.outboxSenderModeAuto,
    };
  }
  if (task.authorKind === "chat_turn") {
    const botName = task.botName?.trim() || attribution?.bot?.name?.trim() || undefined;
    const name = botName || workbenchText.outboxSenderChat;
    return {
      name,
      botID,
      botAvatar,
      botDisabled,
      botName,
      botOwnerPlugin,
      pluginBadge: botOwnerPlugin,
      initial: botInitials(name),
      avatarClass: "bg-option-7-bg text-option-7-fg border border-option-7-fg/25",
      modeNote:
        task.status === "draft"
          ? workbenchText.outboxSenderModeChatDraft
          : workbenchText.outboxSenderModeChatSend,
    };
  }
  if (task.authorKind === "external_agent") {
    return {
      name: task.botName?.trim() || workbenchText.outboxSenderExternal,
      initial: workbenchText.outboxSenderExternalInitial,
      avatarClass: "bg-muted text-foreground",
      modeNote: workbenchText.outboxSenderExternal,
    };
  }
  const fallback = task.botName?.trim() || authorKindLabels[task.authorKind ?? ""] || outboxText.unknown;
  return {
    name: fallback,
    initial: botInitials(fallback),
    avatarClass: "bg-muted text-foreground",
    modeNote: "",
  };
}

/** OutboxSenderAvatar renders the shared BotAvatar for named bots and preserves manual/system sender badges. */
export function OutboxSenderAvatar({
  sender,
  size = "sm",
}: {
  sender: ReturnType<typeof outboxSenderDisplay>;
  size?: "xs" | "sm";
}) {
  if (sender.botName) {
    return (
      <BotAvatar
        id={sender.botID}
        avatar={sender.botAvatar}
        name={sender.botName}
        disabled={sender.botDisabled}
        size={size}
      />
    );
  }
  return (
    <span
      aria-hidden="true"
      className={cn(
        "inline-flex shrink-0 select-none items-center justify-center font-semibold leading-none",
        size === "xs"
          ? "size-4 rounded-[4px] text-[9.5px]"
          : "size-5 rounded-[5px] text-[10.5px]",
        sender.avatarClass,
      )}
    >
      {sender.initial}
    </span>
  );
}

export function outboxEnvelopeStatus(task: OutboxTask): {
  label: string;
  sub: string;
  dotClass: string;
  textClass: string;
} {
  switch (task.status) {
    case "draft": {
      const parts = [
        outboxHoldReasonText(task.holdReason),
        task.scheduledAt
          ? formatMessage(workbenchText.outboxScheduledDraftSub, { time: formatDateTime(task.scheduledAt) })
          : "",
      ].filter(Boolean);
      return {
        label: workbenchText.outboxGroupDraft,
        sub: parts.join(" · "),
        dotClass: "bg-warning",
        textClass: "text-warning",
      };
    }
    case "scheduled":
      return {
        label: workbenchText.outboxStatusScheduled,
        sub: task.scheduledAt
          ? formatMessage(workbenchText.outboxScheduledSendSub, { time: formatDateTime(task.scheduledAt) })
          : "",
        dotClass: "bg-primary",
        textClass: "text-foreground",
      };
    case "pending":
      return {
        label: workbenchText.outboxStatusQueued,
        sub: `${task.doneCount ?? 0} / ${task.totalCount ?? 0}`,
        dotClass: "bg-warning",
        textClass: "text-warning",
      };
    case "running":
      return {
        label: workbenchText.outboxStatusSending,
        sub: `${task.doneCount ?? 0} / ${task.totalCount ?? 0}`,
        dotClass: "bg-primary",
        textClass: "text-foreground",
      };
    case "done":
      return {
        label: workbenchText.outboxStatusDelivered,
        sub: task.updatedAt ? formatDateTime(task.updatedAt) : "",
        dotClass: "bg-success",
        textClass: "text-success",
      };
    case "partial":
      return {
        label: workbenchText.outboxStatusPartial,
        sub: formatMessage(workbenchText.outboxPartialSub, {
          done: task.doneCount ?? 0,
          failed: task.failedCount ?? 0,
        }),
        dotClass: "bg-warning",
        textClass: "text-warning",
      };
    case "failed":
      return {
        label: workbenchText.outboxStatusFailed,
        sub: formatMessage(workbenchText.outboxFailedSub, { failed: task.failedCount ?? 0 }),
        dotClass: "bg-destructive",
        textClass: "text-destructive",
      };
    case "canceled":
      return {
        label: workbenchText.outboxStatusCanceled,
        sub: workbenchText.outboxCanceledSub,
        dotClass: "bg-faint",
        textClass: "text-muted-foreground",
      };
    default:
      return {
        label: task.status || outboxText.unknown,
        sub: "",
        dotClass: "bg-faint",
        textClass: "text-muted-foreground",
      };
  }
}

function isTargetUncertainOrPartial(target: OutboxTargetDetail): boolean {
  if (target.outcomeUnknown) return true;
  return target.status === "failed" && (target.messageIDs?.length ?? 0) > 0;
}

function generateRequestID(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `req_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`;
}

function MediaItemPreview({ item, inverted = false }: { item: OutboxContentItem; inverted?: boolean }) {
  const mediaList = item.media ?? [];
  if (mediaList.length === 0 && (item.type === "text" || item.type === "mixed")) return null;
  if (mediaList.length === 0) {
    return (
      <div
        className={cn(
          "inline-flex items-center gap-1.5 rounded-control px-2.5 py-1.5 text-xs",
          inverted ? "bg-background/10 text-primary-foreground/85" : "border bg-muted/40 text-muted-foreground",
        )}
      >
        <Paperclip className="size-3.5 shrink-0" aria-hidden />
        <span>{item.type || outboxText.unknown}</span>
      </div>
    );
  }
  return (
    <div className="flex flex-wrap gap-2">
      {mediaList.map((m, idx) => {
        const isImage = m.type === "image" || m.mimeType?.startsWith("image/");
        return (
          <div
            key={`${m.url ?? m.name ?? idx}`}
            className={cn(
              "flex max-w-full items-center gap-2 rounded-card px-2.5 py-2 text-xs",
              inverted ? "bg-background/10 text-primary-foreground" : "border border-border-subtle bg-sidebar text-foreground",
            )}
          >
            {isImage ? (
              <ImageIcon className="size-4 shrink-0 opacity-80" aria-hidden />
            ) : (
              <FileText className="size-4 shrink-0 opacity-80" aria-hidden />
            )}
            <div className="min-w-0">
              <div className="truncate font-medium">
                {m.name || m.type || item.type || workbenchText.outboxAttachment}
              </div>
              {(m.mimeType || m.url) && (
                <div className={cn("truncate text-[11px]", inverted ? "opacity-70" : "text-muted-foreground")}>
                  {m.mimeType || m.url}
                </div>
              )}
            </div>
          </div>
        );
      })}
    </div>
  );
}

/**
 * OriginalMessageCapsule is the UNIQUE entry point for viewing the triggering message and its
 * preceding context (SPEC §5.5.2, D-25). Before expanding it displays ONLY snapshot sender name
 * and time (never fabricates a count). Expanding requests context?before=4&after=0 and reports
 * the actual preceding message count, with snapshot fallback and retry on error.
 */
function OriginalMessageCapsule({ task }: { task: OutboxTask }) {
  const [open, setOpen] = useState(false);
  const trigger = task.trigger;
  const snapshot = task.triggerSnapshot;
  const hasMessageLink = Boolean(trigger?.channelID && trigger.sessionID && trigger.messageID);
  const hasSnapshot = Boolean(snapshot?.preview || snapshot?.senderName);

  const contextQuery = useQuery({
    queryKey: outboxKeys.messageContext(
      trigger?.channelID ?? "",
      trigger?.sessionID ?? "",
      trigger?.messageID ?? "",
    ),
    enabled: open && hasMessageLink,
    retry: false,
    staleTime: 60_000,
    queryFn: () =>
      unwrap<MessageContextResp>(
        client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context", {
          params: {
            path: {
              channelID: trigger!.channelID!,
              sessionID: trigger!.sessionID!,
              messageID: trigger!.messageID!,
            },
            query: {
              before: 4,
              after: 0,
            },
          },
        }),
      ),
  });

  const targetMsg: ContextMessage | undefined = contextQuery.data?.target;
  const beforeMsgs: ContextMessage[] = useMemo(() => {
    const items = contextQuery.data?.items ?? [];
    if (!targetMsg?.id) return items;
    return items.filter((m) => m.id !== targetMsg.id);
  }, [contextQuery.data?.items, targetMsg?.id]);

  if (!hasMessageLink && !hasSnapshot) return null;

  const snapshotTime = snapshot?.time ? formatRelative(snapshot.time) : "";
  const collapsedMeta = [snapshot?.senderName, snapshotTime].filter(Boolean).join(" ");

  const capsuleLabel = !open
    ? collapsedMeta
      ? formatMessage(workbenchText.outboxViewTriggerWithMeta, { meta: collapsedMeta })
      : workbenchText.outboxViewTrigger
    : hasMessageLink && contextQuery.data
      ? formatMessage(workbenchText.outboxHideTriggerWithCount, { count: beforeMsgs.length })
      : workbenchText.outboxHideTrigger;

  const renderContextBubble = (msg: ContextMessage, isTarget: boolean) => {
    const author = msg.senderName || msg.senderID || outboxText.unknown;
    const when = msg.time ? formatRelative(msg.time) : "";
    return (
      <div key={msg.id} className="flex items-start gap-2">
        <span className="inline-flex size-7 shrink-0 items-center justify-center rounded-full bg-option-6-bg text-xs font-semibold text-option-6-fg">
          {botInitials(author)}
        </span>
        <div className="flex min-w-0 max-w-[520px] flex-col gap-1">
          <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] text-muted-foreground">
            <span>{author}</span>
            {when && <span>· {when}</span>}
            {isTarget && (
              <span className="rounded-chip bg-muted px-1.5 py-0.5 text-[10.5px] font-medium text-foreground">
                {workbenchText.outboxRepliedMessage}
              </span>
            )}
          </div>
          <div className="rounded-[4px_14px_14px_14px] bg-background px-3 py-2 text-[13px] leading-relaxed whitespace-pre-wrap wrap-anywhere text-foreground shadow-xs">
            {msg.content || outboxText.noTextContent}
          </div>
        </div>
      </div>
    );
  };

  return (
    <div data-original-message-capsule="" className="flex flex-col gap-2.5">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="inline-flex h-[26px] items-center gap-1.5 self-center rounded-pill bg-background px-2.5 text-xs text-sidebar-foreground shadow-xs transition-colors hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        {open ? (
          <ChevronDown aria-hidden className="size-3.5 shrink-0" />
        ) : (
          <ChevronUp aria-hidden className="size-3.5 shrink-0" />
        )}
        <span>{capsuleLabel}</span>
      </button>

      {open && (
        <div
          data-original-message-panel=""
          className="flex flex-col gap-2.5 border-b border-dashed border-input pb-3"
        >
          {hasMessageLink && contextQuery.isPending ? (
            <div className="grid gap-2">
              <Skeleton className="h-10 w-3/4" />
              <Skeleton className="h-12 w-4/5" />
            </div>
          ) : hasMessageLink && contextQuery.error ? (
            <div className="flex flex-col gap-2 rounded-card border border-border-subtle bg-background p-3 text-xs">
              {snapshot?.preview ? (
                <div className="space-y-1">
                  <div className="text-[11px] text-muted-foreground">
                    {collapsedMeta
                      ? formatMessage(workbenchText.outboxSnapshotWithMeta, { meta: collapsedMeta })
                      : workbenchText.outboxSnapshotLabel}
                  </div>
                  <p className="whitespace-pre-wrap wrap-anywhere text-foreground">{snapshot.preview}</p>
                </div>
              ) : (
                <p className="text-muted-foreground">{errorMessage(contextQuery.error)}</p>
              )}
              <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                <span>{workbenchText.outboxContextOffline}</span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void contextQuery.refetch()}
                >
                  <RefreshCw className="size-3" aria-hidden />
                  {workbenchText.outboxRetry}
                </Button>
              </div>
            </div>
          ) : hasMessageLink && contextQuery.data ? (
            <>
              {beforeMsgs.map((m) => renderContextBubble(m, false))}
              {targetMsg && renderContextBubble(targetMsg, true)}
            </>
          ) : (
            <div className="flex items-start gap-2">
              <span className="inline-flex size-7 shrink-0 items-center justify-center rounded-full bg-option-6-bg text-xs font-semibold text-option-6-fg">
                {botInitials(snapshot?.senderName || "?")}
              </span>
              <div className="flex min-w-0 max-w-[520px] flex-col gap-1">
                <div className="flex items-center gap-1.5 text-[11.5px] text-muted-foreground">
                  <span>{snapshot?.senderName || outboxText.unknown}</span>
                  {snapshotTime && <span>· {snapshotTime}</span>}
                  <span className="rounded-chip bg-muted px-1.5 py-0.5 text-[10.5px] text-foreground">
                    {workbenchText.outboxRepliedMessage}
                  </span>
                </div>
                <div className="rounded-[4px_14px_14px_14px] bg-background px-3 py-2 text-[13px] leading-relaxed whitespace-pre-wrap wrap-anywhere text-foreground shadow-xs">
                  {snapshot?.preview || outboxText.noTextContent}
                </div>
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function OutboxTargetLabel({
  target,
  showOfflineDetail = false,
}: {
  target: OutboxTargetDetail;
  showOfflineDetail?: boolean;
}) {
  const queryClient = useQueryClient();
  const cachedChannels = queryClient.getQueryData<Channel[]>(channelKeys.all());
  const targetIcon = target.channelID ? cachedChannels?.find((c) => c.id === target.channelID)?.icon : undefined;
  const hasHydrated = Boolean(target.channelName || target.sessionName);
  const channelText = target.channelName || target.channelID || outboxText.unknown;
  const sessionText = target.sessionName || target.sessionID || outboxText.unknown;
  return (
    <div className="grid min-w-0 gap-0.5">
      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
        {target.channelType && <ChannelIcon type={target.channelType} icon={targetIcon} size={15} tone="tinted" />}
        {hasHydrated ? (
          <span className="truncate text-[13px]">
            <span className="font-medium text-foreground">{sessionText}</span>
            <span className="text-muted-foreground"> · {channelText}</span>
          </span>
        ) : target.channelID ? (
          <SourceScope channelID={target.channelID} sessionIDs={target.sessionID ? [target.sessionID] : []} />
        ) : (
          <span className="truncate text-[13px]">{target.sessionID || outboxText.unknown}</span>
        )}
        {target.channelOnline === false && (
          <Badge tone="warning" className="shrink-0 whitespace-nowrap">
            {shared.statusOffline}
          </Badge>
        )}
        {target.outcomeUnknown && (
          <Badge tone="danger" className="shrink-0 whitespace-nowrap">
            {shared.statusOutcomeUnknown}
          </Badge>
        )}
      </div>
      {showOfflineDetail && target.channelOnline === false && (
        <span className="text-xs text-warning">{workbenchText.outboxChannelOfflineHint}</span>
      )}
    </div>
  );
}

function TargetResultsList({
  targets,
  selectedContents,
}: {
  targets?: OutboxTargetDetail[];
  selectedContents?: OutboxCandidate["contents"];
}) {
  const locale = useLocale();
  if (!targets?.length) return <p className="text-xs text-muted-foreground">{outboxText.noTargetDetailsYet}</p>;
  return (
    <ul className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card">
      {targets.map((target, index) => {
        const finalContents = target.finalContents;
        const hookRevision = target.hookRevision;
        const rewritten =
          !!finalContents?.length && (!selectedContents || !contentsEqual(finalContents, selectedContents));
        const showFrozen = !!hookRevision || rewritten;
        const frozenText = contentItemsText(finalContents);
        const frozenOthers = (finalContents ?? [])
          .filter((c) => !(c.type === "text" && c.content))
          .map((c) => c.type || outboxText.unknown);
        const isFailed = target.status === "failed";
        return (
          <li
            key={target.position ?? `${target.channelID}:${target.sessionID}:${index}`}
            className={cn(
              "grid gap-1.5 px-3 py-2.5 text-sm",
              isFailed && "bg-destructive-soft/30",
            )}
          >
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0 flex-1">
                <OutboxTargetLabel target={target} showOfflineDetail={target.status === "pending"} />
              </div>
              <div className="flex shrink-0 items-center gap-2">
                {target.finishedAt && (
                  <span className="text-xs text-muted-foreground tabular whitespace-nowrap">
                    {formatRelative(target.finishedAt)}
                  </span>
                )}
                <StatusBadge status={target.status} className="shrink-0 whitespace-nowrap" />
              </div>
            </div>
            {target.error && (
              <code className="font-mono text-[11.5px] leading-relaxed text-destructive wrap-anywhere">
                {target.error}
              </code>
            )}
            {showFrozen && (
              <div className="grid gap-1 rounded-control border border-border-subtle bg-muted/30 px-2.5 py-2 text-xs">
                {finalContents?.length ? (
                  <div className="grid gap-0.5">
                    <span className="font-medium text-muted-foreground">{outboxText.frozenFinalContent}</span>
                    {frozenText ? (
                      <p className="text-foreground whitespace-pre-wrap wrap-anywhere">{frozenText}</p>
                    ) : (
                      <p className="text-muted-foreground">{outboxText.noTextContent}</p>
                    )}
                    {frozenOthers.length > 0 && (
                      <p className="text-muted-foreground">
                        {outboxText.additionalContent}
                        {frozenOthers.join(locale === "zh-Hans" ? "、" : ", ")}
                      </p>
                    )}
                  </div>
                ) : null}
              </div>
            )}
          </li>
        );
      })}
    </ul>
  );
}

export type OutboxConfirmMode = "none" | "discard" | "cancel" | "retry";

export interface OutboxDetailHeaderCtrl {
  task: OutboxTask | undefined;
  flags: {
    isDraft: boolean;
    isScheduled: boolean;
    isCancellable: boolean;
    isDone: boolean;
    canRetry: boolean;
  };
  isApproving: boolean;
  approveDisabled: boolean;
  retryPending: boolean;
  onApprove: () => void;
  onOpenConfirm: (mode: OutboxConfirmMode) => void;
  onToggleScheduleEdit: () => void;
  onCopyAll: () => Promise<void>;
}

export interface OutboxDetailBodyCtrl {
  detail: {
    error: unknown;
    isPending: boolean;
    refetch: () => Promise<unknown>;
  };
  task: OutboxTask | undefined;
  title: string;
  flags: {
    isDraft: boolean;
    isScheduled: boolean;
    needsManualResolve: boolean;
    isResolvedAlready: boolean;
  };
  candidates: OutboxCandidate[];
  targets: OutboxTargetDetail[];
  keptTargets: OutboxTargetDetail[];
  isMultiTarget: boolean;
  activeCandidate: OutboxCandidate | undefined;
  sentCandidateForResolve: OutboxCandidate | undefined;
  draft: OutboxDraftSnapshot;
  normalizedWorking: OutboxContentItem[];
  isApproving: boolean;
  editCandidateMismatch: boolean;
  multiTargetBlockedByCandidate: boolean;
  confirm: {
    mode: OutboxConfirmMode;
    setMode: (mode: OutboxConfirmMode) => void;
    cancelDiscardRef: RefObject<HTMLButtonElement | null>;
    discard: () => void;
    discardPending: boolean;
    cancel: () => void;
    cancelPending: boolean;
    retry: () => void;
    retryPending: boolean;
  };
  schedule: {
    editing: boolean;
    setEditing: (editing: boolean) => void;
    name: string;
    setName: (name: string) => void;
    at: string;
    setAt: (at: string) => void;
    submit: () => void;
    isPending: boolean;
  };
  resolve: {
    note: string;
    setNote: (note: string) => void;
    selectedIndexes: number[];
    toggleIndex: (index: number) => void;
    submit: (kind: "mark_resolved" | "create_remaining_draft") => void;
    isPending: boolean;
    pendingKind: "mark_resolved" | "create_remaining_draft" | undefined;
  };
  editor: {
    selectCandidate: (position: number | undefined) => void;
    toggleExcludedTarget: (position: number) => void;
    enterEdit: (forceStripMultiTarget?: boolean) => void;
    cancelEdit: () => Promise<void>;
    submitEdit: () => Promise<void>;
    mutateBubble: (updater: (items: OutboxContentItem[]) => OutboxContentItem[]) => void;
    moveBubble: (index: number, delta: -1 | 1) => void;
    removeBubble: (index: number) => void;
    addTextBubble: () => void;
    loadConflictRemote: () => Promise<void>;
    adoptConflictRemote: () => void;
    overwriteConflictWithLocal: () => Promise<void>;
    copyAllMessages: () => Promise<void>;
  };
  onOpenOutbox?: (nextOutboxID: string) => void;
}

export interface OutboxDetailController
  extends Omit<OutboxDetailHeaderCtrl, "flags">,
    Omit<OutboxDetailBodyCtrl, "flags"> {
  taskID: string;
  hasConflict: boolean;
  flags: OutboxDetailHeaderCtrl["flags"] & OutboxDetailBodyCtrl["flags"];
}

export function useOutboxDetailController(
  taskID: string,
  options?: {
    onCompletedAction?: () => void;
    onOpenOutbox?: (nextOutboxID: string) => void;
    onChanged?: () => void;
    shortcutsEnabled?: boolean;
  },
): OutboxDetailController {
  const { onCompletedAction, onOpenOutbox, onChanged, shortcutsEnabled = true } = options ?? {};
  const queryClient = useQueryClient();
  const cancelDiscardRef = useRef<HTMLButtonElement>(null);

  const detail = useQuery({
    queryKey: outboxKeys.detail(taskID),
    enabled: Boolean(taskID),
    queryFn: () =>
      unwrap<OutboxTask>(
        client.GET("/api/v1/outbox/{outboxID}", { params: { path: { outboxID: taskID } } }),
      ),
    refetchOnMount: "always",
    refetchInterval: (q) => (isActiveStatus(q.state.data?.status) ? 3000 : false),
  });

  const task = detail.data;
  const detailRefetch = detail.refetch;

  const invalidateAll = () => {
    void queryClient.invalidateQueries({ queryKey: outboxKeys.all() });
    void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
    onChanged?.();
  };

  const sessionCallbacks = useMemo(
    () => ({
      onMutated: () => {
        void queryClient.invalidateQueries({ queryKey: outboxKeys.all() });
        void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
        onChanged?.();
      },
      onDetachedSaved: () => {
        void queryClient.invalidateQueries({ queryKey: outboxKeys.all() });
        void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
      },
      onDetachedError: (err: unknown) => {
        toast.error(liveCopy(() => formatMessage(workbenchText.outboxUnsavedSyncError, { error: errorMessage(err) })));
      },
      refetchTask: async () => (await detailRefetch()).data,
    }),
    [queryClient, onChanged, detailRefetch],
  );

  const { session, snapshot, getAttachment } = useOutboxDraftSession(taskID, sessionCallbacks);

  const [confirmMode, setConfirmMode] = useState<OutboxConfirmMode>("none");
  const [editingSchedule, setEditingSchedule] = useState(false);
  const [scheduleName, setScheduleName] = useState("");
  const [scheduleAt, setScheduleAt] = useState("");
  const [resolveNote, setResolveNote] = useState("");
  const [selectedResolveIndexes, setSelectedResolveIndexes] = useState<number[]>([]);

  useEffect(() => {
    if (task) {
      session.syncTask(task);
    }
  }, [session, task]);

  useEffect(() => {
    setConfirmMode("none");
    setEditingSchedule(false);
    setResolveNote("");
    setSelectedResolveIndexes([]);
  }, [taskID]);

  useEffect(() => {
    if (confirmMode === "discard") {
      requestAnimationFrame(() => cancelDiscardRef.current?.focus());
    }
  }, [confirmMode]);

  const isDraft = task?.status === "draft";
  const isScheduled = task?.status === "scheduled";
  const isCancellable = task?.status === "scheduled" || task?.status === "pending" || task?.status === "running";
  const isDone = task?.status === "done";

  const candidates = useMemo(
    () => mergeCandidates(task?.candidates, snapshot.candidateOverrides),
    [task?.candidates, snapshot.candidateOverrides],
  );

  const targets = useMemo(
    () => [...(task?.targets ?? [])].sort((a, b) => (a.position ?? 0) - (b.position ?? 0)),
    [task?.targets],
  );

  const keptTargets = targets.filter((t) => !snapshot.excludedTargets.includes(t.position ?? 0));
  const isMultiTarget = keptTargets.length > 1;

  const hasUncertainOrPartial = useMemo(() => targets.some(isTargetUncertainOrPartial), [targets]);
  const isResolvedAlready = Boolean(task?.resolvedAt);
  const needsManualResolve = hasUncertainOrPartial && !isResolvedAlready && !isDraft;
  const canRetry =
    !hasUncertainOrPartial &&
    !!task?.status &&
    terminalOutboxStatuses.includes(task.status) &&
    (task.failedCount ?? 0) > 0;

  const approve = useMutation({
    mutationFn: async (attachment: OutboxDraftAttachment) => {
      const prepared = await session.drainForApprove(task?.candidates);
      if (!attachment.isActive()) return null as OutboxTask | null;
      return unwrap<OutboxTask>(
        client.POST("/api/v1/outbox/{outboxID}/approve", {
          params: { path: { outboxID: taskID } },
          body: {
            expectedRevision: task?.revision ?? 1,
            requestID: generateRequestID(),
            candidateIndex: prepared.candidateIndex,
            candidateDigest: prepared.candidateDigest,
            excludedTargetIDs: prepared.excludedTargetIDs,
          },
        }),
      );
    },
    onSuccess: (resp, attachment) => {
      if (!resp) return;
      invalidateAll();
      if (!attachment.isActive()) return;
      session.finishApproveSuccess(attachment.id);
      setConfirmMode("none");
      const isSched = resp.status === "scheduled";
      toast.success(
        liveCopy(() =>
          isSched ? workbenchText.outboxApprovedScheduledToast : workbenchText.outboxApprovedQueuedToast,
        ),
      );
      onCompletedAction?.();
    },
    onError: (e, attachment) => {
      if (!attachment.isActive()) return;
      session.finishApproveError(e, attachment.id);
    },
    onSettled: (_data, _err, attachment) => {
      session.endApprove(attachment.id);
    },
  });

  const discard = useMutation({
    mutationFn: async () => {
      const attachment = getAttachment();
      await unwrap(client.POST("/api/v1/outbox/{outboxID}/discard", { params: { path: { outboxID: taskID } } }));
      return attachment;
    },
    onSuccess: (attachment) => {
      invalidateAll();
      if (!attachment?.isActive()) return;
      setConfirmMode("none");
      toast.success(liveCopy(() => workbenchText.outboxDiscardedToast));
      onCompletedAction?.();
    },
    onError: (e) => {
      if (!getAttachment()?.isActive()) return;
      session.setInlineError(errorMessage(e));
    },
  });

  const cancelTask = useMutation({
    mutationFn: async () => {
      const attachment = getAttachment();
      await unwrap(client.POST("/api/v1/outbox/{outboxID}/cancel", { params: { path: { outboxID: taskID } } }));
      return attachment;
    },
    onSuccess: (attachment) => {
      invalidateAll();
      if (!attachment?.isActive()) return;
      setConfirmMode("none");
      toast.success(liveCopy(() => outboxText.remainingSendsCanceled));
    },
    onError: (e) => {
      if (!getAttachment()?.isActive()) return;
      session.setInlineError(errorMessage(e));
    },
  });

  const retryTask = useMutation({
    mutationFn: async () => {
      const attachment = getAttachment();
      await unwrap(client.POST("/api/v1/outbox/{outboxID}/retry", { params: { path: { outboxID: taskID } } }));
      return attachment;
    },
    onSuccess: (attachment) => {
      invalidateAll();
      if (!attachment?.isActive()) return;
      setConfirmMode("none");
      toast.success(liveCopy(() => outboxText.retryTaskCreated));
    },
    onError: (e) => {
      if (!getAttachment()?.isActive()) return;
      session.setInlineError(errorMessage(e));
    },
  });

  const resolveTask = useMutation({
    mutationFn: async (actionKind: "mark_resolved" | "create_remaining_draft") => {
      const attachment = getAttachment();
      const resp = await unwrap<OutboxResolveResp>(
        client.POST("/api/v1/outbox/{outboxID}/resolve", {
          params: { path: { outboxID: taskID } },
          body: {
            action: actionKind,
            requestID: generateRequestID(),
            ...(actionKind === "create_remaining_draft"
              ? { selectedContentIndexes: [...selectedResolveIndexes].sort((a, b) => a - b) }
              : {}),
            ...(resolveNote.trim() ? { note: resolveNote.trim() } : {}),
          },
        }),
      );
      return { resp, attachment };
    },
    onSuccess: ({ resp, attachment }, actionKind) => {
      invalidateAll();
      if (!attachment?.isActive()) return;
      session.setInlineError("");
      setResolveNote("");
      setSelectedResolveIndexes([]);
      toast.success(
        liveCopy(() =>
          actionKind === "mark_resolved"
            ? workbenchText.outboxResolvedDoneToast
            : workbenchText.outboxResolvedDraftToast,
        ),
      );
      if (actionKind === "create_remaining_draft" && resp.draft?.id) {
        onOpenOutbox?.(resp.draft.id);
      } else if (actionKind === "mark_resolved") {
        onCompletedAction?.();
      }
    },
    onError: (e) => {
      if (!getAttachment()?.isActive()) return;
      session.setInlineError(errorMessage(e));
    },
  });

  const updateSchedule = useMutation({
    mutationFn: async () => {
      const attachment = getAttachment();
      const unchanged = scheduleAt === toLocalInput(task?.scheduledAt);
      await unwrap(
        client.PUT("/api/v1/outbox/{outboxID}", {
          params: { path: { outboxID: taskID } },
          body: {
            name: scheduleName.trim(),
            ...(unchanged ? {} : { scheduledAt: fromLocalInput(scheduleAt) }),
          },
        }),
      );
      return attachment;
    },
    onSuccess: (attachment) => {
      invalidateAll();
      if (!attachment?.isActive()) return;
      setEditingSchedule(false);
      session.setInlineError("");
      toast.success(liveCopy(() => outboxText.scheduleUpdated));
    },
    onError: (e) => {
      if (!getAttachment()?.isActive()) return;
      session.setInlineError(errorMessage(e));
    },
  });

  const activeCandidate =
    snapshot.selectedCandidate !== undefined
      ? candidates.find((c) => (c.position ?? 0) === snapshot.selectedCandidate)
      : undefined;

  const sentCandidateForResolve = useMemo(() => {
    if (task?.selectedCandidate !== undefined && task.selectedCandidate !== null) {
      return candidates.find((c) => c.position === task.selectedCandidate) ?? candidates[0];
    }
    return candidates[0];
  }, [candidates, task?.selectedCandidate]);

  const title = task ? outboxTaskName(task) : outboxText.sendTask;
  const isApproving = snapshot.approving || approve.isPending;
  const normalizedWorking = normalizeContentsForSave(snapshot.workingContents, isMultiTarget);
  const editCandidateMismatch =
    snapshot.addingCandidate &&
    snapshot.workingCandidate != null &&
    snapshot.selectedCandidate !== snapshot.workingCandidate.position;
  const multiTargetBlockedByCandidate =
    isDraft && isMultiTarget && !snapshot.addingCandidate && hasSingleTargetOnlyFeatures(activeCandidate?.contents);
  const editBlockingApprove =
    snapshot.creatingCandidate ||
    snapshot.hasConflict ||
    (snapshot.addingCandidate &&
      (!snapshot.workingCandidate || normalizedWorking.length === 0 || snapshot.hasSaveError || editCandidateMismatch));
  const approveDisabled =
    snapshot.selectedCandidate === undefined ||
    keptTargets.length === 0 ||
    isApproving ||
    editBlockingApprove ||
    multiTargetBlockedByCandidate;

  const handleApprove = () => {
    const attachment = getAttachment();
    if (!attachment?.isActive() || approveDisabled || !session.beginApprove(attachment.id)) return;
    approve.mutate(attachment);
  };

  useEffect(() => {
    if (!shortcutsEnabled) return;
    const hasBlockingOverlay = (): boolean => {
      if (confirmMode !== "none") return true;
      return Boolean(
        document.querySelector(
          '[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"], [aria-modal="true"], [role="menu"][data-state="open"]',
        ),
      );
    };

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return;
      if (hasBlockingOverlay()) return;
      if (isDraft && (event.metaKey || event.ctrlKey) && event.key === "Enter") {
        event.preventDefault();
        const attachment = getAttachment();
        if (!attachment?.isActive() || approveDisabled || !session.beginApprove(attachment.id)) return;
        approve.mutate(attachment);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [isDraft, shortcutsEnabled, confirmMode, approveDisabled, session, approve, getAttachment]);

  const copyAllMessages = async () => {
    const singleTargetFinal =
      !isDraft && targets.length === 1 && targets[0]?.finalContents?.length
        ? targets[0].finalContents
        : undefined;
    const items = snapshot.addingCandidate
      ? snapshot.workingContents
      : !isDraft
        ? (singleTargetFinal ?? sentCandidateForResolve?.contents ?? activeCandidate?.contents)
        : (activeCandidate ?? sentCandidateForResolve)?.contents;
    const text = contentItemsText(items);
    try {
      await copyTextToClipboard(text);
      toast.success(shared.copied);
    } catch {
      toast.error(shared.copyFailed);
    }
  };

  const submitCandidateEdit = async () => {
    const attachment = getAttachment();
    const saved = await session.submitEdit();
    if (saved && attachment?.isActive()) {
      toast.success(liveCopy(() => outboxText.candidateAddedAutoSelected));
    }
  };

  const toggleScheduleEdit = () => {
    setScheduleName(task?.name ?? "");
    setScheduleAt(toLocalInput(task?.scheduledAt));
    setEditingSchedule((v) => !v);
  };

  return {
    taskID,
    detail: {
      error: detail.error,
      isPending: detail.isPending,
      refetch: () => detail.refetch(),
    },
    task,
    title,
    hasConflict: snapshot.hasConflict,
    flags: {
      isDraft,
      isScheduled,
      isCancellable,
      isDone,
      canRetry,
      needsManualResolve,
      isResolvedAlready,
    },
    candidates,
    targets,
    keptTargets,
    isMultiTarget,
    activeCandidate,
    sentCandidateForResolve,
    draft: snapshot,
    normalizedWorking,
    isApproving,
    approveDisabled,
    editCandidateMismatch,
    multiTargetBlockedByCandidate,
    retryPending: retryTask.isPending,
    onApprove: handleApprove,
    onOpenConfirm: setConfirmMode,
    onToggleScheduleEdit: toggleScheduleEdit,
    onCopyAll: copyAllMessages,
    confirm: {
      mode: confirmMode,
      setMode: setConfirmMode,
      cancelDiscardRef,
      discard: () => discard.mutate(),
      discardPending: discard.isPending,
      cancel: () => cancelTask.mutate(),
      cancelPending: cancelTask.isPending,
      retry: () => retryTask.mutate(),
      retryPending: retryTask.isPending,
    },
    schedule: {
      editing: editingSchedule,
      setEditing: setEditingSchedule,
      name: scheduleName,
      setName: setScheduleName,
      at: scheduleAt,
      setAt: setScheduleAt,
      submit: () => updateSchedule.mutate(),
      isPending: updateSchedule.isPending,
    },
    resolve: {
      note: resolveNote,
      setNote: setResolveNote,
      selectedIndexes: selectedResolveIndexes,
      toggleIndex: (idx) =>
        setSelectedResolveIndexes((prev) =>
          prev.includes(idx) ? prev.filter((i) => i !== idx) : [...prev, idx],
        ),
      submit: (kind) => resolveTask.mutate(kind),
      isPending: resolveTask.isPending,
      pendingKind: resolveTask.variables,
    },
    editor: {
      selectCandidate: (pos) => session.selectCandidate(pos),
      toggleExcludedTarget: (pos) => session.toggleExcludedTarget(pos),
      enterEdit: (forceStripMultiTarget = false) => {
        void session.enterEdit(task?.candidates, forceStripMultiTarget);
      },
      cancelEdit: () => session.cancelEdit(),
      submitEdit: submitCandidateEdit,
      mutateBubble: (updater) => session.mutateBubble(updater),
      moveBubble: (index, delta) => session.moveBubble(index, delta),
      removeBubble: (index) => session.removeBubble(index),
      addTextBubble: () => session.addTextBubble(),
      loadConflictRemote: () => session.loadConflictRemote(),
      adoptConflictRemote: () => session.adoptConflictRemote(),
      overwriteConflictWithLocal: () => session.overwriteConflictWithLocal(),
      copyAllMessages,
    },
    onOpenOutbox,
  };
}

/**
 * OutboxDetailHeaderActions renders the right-aligned action buttons inside PageHeader (SPEC §5.5.2).
 */
export function OutboxDetailHeaderActions({ ctrl }: { ctrl: OutboxDetailHeaderCtrl }) {
  useLocale();
  const { task, flags } = ctrl;
  if (!task) return null;

  if (flags.isDraft) {
    return (
      <div className="flex items-center gap-1.5">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={ctrl.isApproving}
          onClick={() => ctrl.onOpenConfirm("discard")}
          className="text-sidebar-foreground hover:bg-destructive-soft hover:text-destructive"
        >
          <span>{workbenchText.outboxDiscard}</span>
        </Button>
        <Button
          type="button"
          size="sm"
          aria-keyshortcuts="Meta+Enter Control+Enter"
          loading={ctrl.isApproving}
          disabled={ctrl.approveDisabled}
          onClick={ctrl.onApprove}
        >
          <Send className="size-3.5" aria-hidden />
          <span>{workbenchText.outboxApproveSend}</span>
          <kbd aria-hidden className="ml-0.5 hidden rounded-chip bg-background/15 px-1 font-mono text-[10px] opacity-85 sm:inline">
            {modShortcut("↵")}
          </kbd>
        </Button>
      </div>
    );
  }

  if (flags.canRetry) {
    return (
      <Button
        type="button"
        size="sm"
        loading={ctrl.retryPending}
        onClick={() => ctrl.onOpenConfirm("retry")}
      >
        <RotateCw className="size-3.5" aria-hidden />
        <span>{workbenchText.outboxRetryFailed}</span>
      </Button>
    );
  }

  if (flags.isScheduled) {
    return (
      <div className="flex items-center gap-1.5">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          onClick={() => ctrl.onOpenConfirm("cancel")}
          className="text-sidebar-foreground hover:bg-destructive-soft hover:text-destructive"
        >
          {workbenchText.outboxCancelSend}
        </Button>
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={ctrl.onToggleScheduleEdit}
        >
          <CalendarClock className="size-3.5" aria-hidden />
          <span>{workbenchText.outboxEditSchedule}</span>
        </Button>
      </div>
    );
  }

  if (flags.isCancellable) {
    return (
      <Button
        type="button"
        variant="ghost"
        size="sm"
        onClick={() => ctrl.onOpenConfirm("cancel")}
        className="text-sidebar-foreground hover:bg-destructive-soft hover:text-destructive"
      >
        <Ban className="size-3.5" aria-hidden />
        <span>{workbenchText.outboxCancelSend}</span>
      </Button>
    );
  }

  if (flags.isDone) {
    return (
      <div className="flex items-center gap-1">
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={workbenchText.outboxCopyAll}
          title={workbenchText.outboxCopyAll}
          onClick={() => void ctrl.onCopyAll()}
        >
          <Copy className="size-3.5" />
        </Button>
      </div>
    );
  }

  return null;
}

/**
 * OutboxDetailBody renders the clean full-page email-envelope + chat-bubble Outbox detail (SPEC §5.5.2, OutboxDetail.dc.html).
 */
export function OutboxDetailBody({ ctrl }: { ctrl: OutboxDetailBodyCtrl }) {
  useLocale();
  const queryClient = useQueryClient();
  const { task, detail, flags, draft, confirm, schedule, resolve, editor, candidates, targets, keptTargets, isMultiTarget } = ctrl;
  const { isDraft, isScheduled, needsManualResolve, isResolvedAlready } = flags;

  const automationQuery = useQuery({
    queryKey: ["automation", task?.automationID ?? ""],
    enabled: Boolean(task?.automationID),
    retry: false,
    queryFn: () =>
      unwrap<Schemas["http.AutomationResp"]>(
        client.GET("/api/v1/automations/{automationID}", {
          params: { path: { automationID: task!.automationID! } },
        }),
      ),
  });
  const botQuery = useQuery({
    queryKey: ["bots", "detail", task?.botID ?? ""],
    enabled: Boolean(task?.botID),
    retry: false,
    queryFn: () =>
      unwrap<Schemas["http.BotResp"]>(
        client.GET("/api/v1/bots/{botID}", {
          params: { path: { botID: task!.botID! } },
        }),
      ),
  });

  if (detail.error) {
    return (
      <div className="mx-auto box-content max-w-(--doc-width) px-6 py-7 sm:px-10">
        <LoadError resource="task" error={detail.error} onRetry={() => void detail.refetch()} />
      </div>
    );
  }

  if (detail.isPending || !task) {
    return (
      <div className="mx-auto box-content grid max-w-(--doc-width) gap-4 px-6 py-7 sm:px-10">
        <Skeleton className="h-7 w-2/3" />
        <Skeleton className="h-20" />
        <Skeleton className="h-44" />
      </div>
    );
  }

  const sender = outboxSenderDisplay(task, {
    bot: botQuery.data,
    automation: automationQuery.data,
  });
  const envStatus = outboxEnvelopeStatus(task);
  const cachedChannels = queryClient.getQueryData<Channel[]>(channelKeys.all());
  const singleTarget = targets.length === 1 ? targets[0] : undefined;
  const singleTargetIcon = singleTarget?.channelID
    ? cachedChannels?.find((c) => c.id === singleTarget.channelID)?.icon
    : undefined;
  const displayCandidate = isDraft
    ? (ctrl.activeCandidate ?? candidates[0])
    : (ctrl.sentCandidateForResolve ?? candidates[0]);
  const singleTargetFinal =
    !isDraft && singleTarget?.finalContents?.length ? singleTarget.finalContents : undefined;
  const singleTargetRewritten = Boolean(
    singleTargetFinal && displayCandidate?.contents && !contentsEqual(singleTargetFinal, displayCandidate.contents),
  );
  const displayContents = singleTargetFinal ?? displayCandidate?.contents ?? [];
  const multiCandidate = candidates.length > 1;
  const showDeliveryTable = !isDraft && (targets.length > 1 || task.status === "failed" || task.status === "partial" || needsManualResolve);
  const editorLocked = ctrl.isApproving || (draft.hasConflict && draft.savingCandidate);

  return (
    <article
      data-outbox-detail=""
      className="mx-auto box-content flex max-w-(--doc-width) flex-col gap-5 px-6 pt-7 pb-14 sm:px-10"
    >
      <p className="m-0 text-xl font-semibold tracking-tight text-foreground">{ctrl.title}</p>

      <dl
        data-outbox-envelope=""
        className="m-0 grid grid-cols-[44px_minmax(0,1fr)] gap-y-1 text-[12.5px]"
      >
        <dt className="m-0 text-xs leading-6 text-muted-foreground">{workbenchText.outboxEnvelopeFrom}</dt>
        <dd className="m-0 flex min-w-0 flex-wrap items-center gap-1.5 leading-6">
          <OutboxSenderAvatar sender={sender} size="sm" />
          <span className="font-medium text-foreground">{sender.name}</span>
          {sender.botName && sender.botOwnerPlugin && (
            <Badge tone="neutral" className="font-mono text-[11px] font-normal">
              {sender.botOwnerPlugin}
            </Badge>
          )}
          {!sender.botName && sender.ruleOwnerPlugin && (
            <Badge tone="neutral" className="font-mono text-[11px] font-normal">
              {sender.ruleOwnerPlugin}
            </Badge>
          )}
          {sender.botName && sender.ruleName && (
            <span className="text-muted-foreground">
              · {sender.ruleName}
              {sender.ruleOwnerPlugin && sender.ruleOwnerPlugin !== sender.botOwnerPlugin
                ? ` (${sender.ruleOwnerPlugin})`
                : ""}
            </span>
          )}
          {sender.modeNote && <span className="text-muted-foreground">{sender.modeNote}</span>}
        </dd>

        <dt className="m-0 text-xs leading-6 text-muted-foreground">{workbenchText.outboxEnvelopeTo}</dt>
        <dd className="m-0 flex min-w-0 flex-wrap items-center gap-1.5 leading-6">
          {singleTarget ? (
            <>
              {singleTarget.channelType && <ChannelIcon type={singleTarget.channelType} icon={singleTargetIcon} size={15} tone="tinted" />}
              <span className="font-medium text-foreground">
                {[singleTarget.channelName || singleTarget.channelID, singleTarget.sessionName || singleTarget.sessionID]
                  .filter(Boolean)
                  .join(" · ")}
              </span>
              {singleTarget.channelOnline === false && (
                <Badge tone="warning" className="whitespace-nowrap">
                  {shared.statusOffline}
                </Badge>
              )}
            </>
          ) : (
            <>
              <span className="font-medium text-foreground">
                {formatMessage(workbenchText.outboxTargetCountOnly, { total: targets.length || task.totalCount || 0 })}
              </span>
              {targets.length > 0 && (
                <span className="min-w-0 flex-1 truncate text-muted-foreground">
                  {targets.map((t) => t.sessionName || t.sessionID || outboxText.unknown).join(", ")}
                </span>
              )}
            </>
          )}
        </dd>

        <dt className="m-0 text-xs leading-6 text-muted-foreground">{workbenchText.outboxEnvelopeStatus}</dt>
        <dd className="m-0 flex min-w-0 flex-wrap items-center gap-1.5 leading-6">
          <span className={cn("inline-flex items-center gap-1.5 font-medium", envStatus.textClass)}>
            <span className={cn("size-[7px] rounded-full", envStatus.dotClass)} aria-hidden />
            <span>{envStatus.label}</span>
          </span>
          {envStatus.sub && <span className="text-muted-foreground">{envStatus.sub}</span>}
        </dd>
      </dl>

      {confirm.mode === "discard" && isDraft && (
        <div
          role="status"
          data-outbox-confirm-bar="discard"
          className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-destructive/30 bg-destructive-soft px-3.5 py-2.5 text-xs"
        >
          <span className="text-destructive">{outboxText.confirmDiscardHint}</span>
          <div className="flex items-center gap-1.5">
            <Button
              ref={confirm.cancelDiscardRef}
              type="button"
              variant="outline"
              size="sm"
              onClick={() => confirm.setMode("none")}
            >
              {outboxText.cancel}
            </Button>
            <Button
              type="button"
              variant="destructive"
              size="sm"
              loading={confirm.discardPending}
              onClick={confirm.discard}
            >
              {outboxText.confirmDiscardInline}
            </Button>
          </div>
        </div>
      )}

      {confirm.mode === "cancel" && (
        <div
          role="status"
          data-outbox-confirm-bar="cancel"
          className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2.5 text-xs"
        >
          <span className="text-foreground">{outboxText.onlyTargetsThatHaveNot}</span>
          <div className="flex items-center gap-1.5">
            <Button type="button" variant="outline" size="sm" onClick={() => confirm.setMode("none")}>
              {outboxText.cancel}
            </Button>
            <Button
              type="button"
              variant="destructive"
              size="sm"
              loading={confirm.cancelPending}
              onClick={confirm.cancel}
            >
              {outboxText.confirmCancelInline}
            </Button>
          </div>
        </div>
      )}

      {confirm.mode === "retry" && (
        <div
          role="status"
          data-outbox-confirm-bar="retry"
          className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2.5 text-xs"
        >
          <span className="text-foreground">{outboxText.allContentWillBeSent}</span>
          <div className="flex items-center gap-1.5">
            <Button type="button" variant="outline" size="sm" onClick={() => confirm.setMode("none")}>
              {outboxText.cancel}
            </Button>
            <Button
              type="button"
              size="sm"
              loading={confirm.retryPending}
              onClick={confirm.retry}
            >
              {outboxText.confirmRetryInline}
            </Button>
          </div>
        </div>
      )}

      {isScheduled && schedule.editing && (
        <form
          className="grid gap-3 rounded-card border border-border-subtle bg-sidebar/60 p-3.5"
          onSubmit={(e) => {
            e.preventDefault();
            schedule.submit();
          }}
        >
          <Field label={outboxText.name}>
            {(p) => (
              <Input
                {...p}
                value={schedule.name}
                onChange={(e) => schedule.setName(e.target.value)}
              />
            )}
          </Field>
          <Field label={outboxText.sendTime} required hint={outboxText.theNewSendTimeMust}>
            {(p) => (
              <Input
                {...p}
                type="datetime-local"
                value={schedule.at}
                onChange={(e) => schedule.setAt(e.target.value)}
              />
            )}
          </Field>
          <div className="flex items-center justify-end gap-2">
            <Button type="button" variant="outline" size="sm" onClick={() => schedule.setEditing(false)}>
              {outboxText.cancel}
            </Button>
            <Button type="submit" size="sm" loading={schedule.isPending}>
              {outboxText.save}
            </Button>
          </div>
        </form>
      )}

      {task.hasNewerDraft && (
        <div
          role="status"
          data-has-newer-draft=""
          className="flex items-start gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2.5 text-xs text-foreground"
        >
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
          <span>{workbenchText.outboxCandidateLimitNotice}</span>
        </div>
      )}

      {draft.hasConflict && (
        <div
          role="alert"
          data-outbox-conflict=""
          className="grid gap-2.5 rounded-card border border-destructive/40 bg-destructive-soft px-3.5 py-3 text-xs text-destructive"
        >
          <p className="font-medium">{workbenchText.outboxConflictBanner}</p>
          {draft.inlineError && <p className="wrap-anywhere opacity-90">{draft.inlineError}</p>}
          {draft.conflictRemote && (
            <div
              data-outbox-conflict-remote=""
              className="grid gap-1.5 rounded-control border border-border bg-background p-2.5 text-foreground"
            >
              <div className="flex items-center justify-between gap-2 text-[11px] font-medium text-muted-foreground">
                <span>
                  {formatMessage(workbenchText.outboxConflictRemoteVersion, {
                    version: draft.conflictRemote.editVersion ?? 1,
                  })}
                </span>
              </div>
              <div className="grid gap-1 text-xs">
                {(draft.conflictRemote.contents ?? []).map((c, idx) => (
                  <p key={idx} className="whitespace-pre-wrap wrap-anywhere">
                    {c.content || outboxText.noTextContent}
                  </p>
                ))}
              </div>
            </div>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <Button type="button" size="sm" variant="outline" onClick={() => void editor.copyAllMessages()}>
              <Copy className="size-3.5" aria-hidden />
              {workbenchText.outboxCopyCurrent}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              loading={draft.loadingConflictRemote}
              disabled={draft.loadingConflictRemote || draft.savingCandidate}
              onClick={() => void editor.loadConflictRemote()}
            >
              <RefreshCw className="size-3.5" aria-hidden />
              {workbenchText.outboxRefreshLatest}
            </Button>
            {draft.conflictRemote && (
              <>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={draft.savingCandidate}
                  onClick={editor.adoptConflictRemote}
                >
                  {workbenchText.outboxAdoptRemote}
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="destructive"
                  loading={draft.savingCandidate}
                  disabled={draft.savingCandidate}
                  onClick={() => void editor.overwriteConflictWithLocal()}
                >
                  {workbenchText.outboxOverwriteRemote}
                </Button>
              </>
            )}
          </div>
        </div>
      )}

      {draft.inlineError && !draft.hasConflict && (
        <div
          role="alert"
          className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive wrap-anywhere"
        >
          {draft.inlineError}
        </div>
      )}

      {needsManualResolve && (
        <section
          data-outbox-resolve-panel=""
          className="grid gap-3 rounded-card border border-warning/50 bg-warning-soft/40 p-3.5"
        >
          <div className="flex items-start gap-2">
            <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
            <div className="grid gap-1">
              <h3 className="text-sm font-semibold text-foreground">{workbenchText.outboxUncertainTitle}</h3>
              <p className="text-xs text-muted-foreground">{workbenchText.outboxUncertainDesc}</p>
            </div>
          </div>

          <Input
            aria-label={workbenchText.outboxResolveNoteAria}
            placeholder={workbenchText.outboxResolveNotePlaceholder}
            value={resolve.note}
            disabled={resolve.isPending}
            onChange={(e) => resolve.setNote(e.target.value)}
          />

          {(ctrl.sentCandidateForResolve?.contents?.length ?? 0) > 0 && (
            <div className="grid gap-2 rounded-control border bg-card p-3">
              <div className="text-xs font-medium text-foreground">{workbenchText.outboxSelectRemainingHeading}</div>
              <div className="grid gap-1.5">
                {(ctrl.sentCandidateForResolve?.contents ?? []).map((item, idx) => {
                  const checked = resolve.selectedIndexes.includes(idx);
                  const preview =
                    item.type === "text" && item.content
                      ? item.content
                      : `[${item.type || workbenchText.outboxMediaFallback}] ${item.media?.[0]?.name ?? item.content ?? ""}`.trim();
                  return (
                    <label
                      key={idx}
                      className="flex cursor-pointer items-start gap-2 rounded-control px-2 py-1.5 text-xs hover:bg-hover"
                    >
                      <Checkbox
                        checked={checked}
                        disabled={resolve.isPending}
                        aria-label={formatMessage(workbenchText.outboxSelectItemAria, { index: idx + 1 })}
                        onCheckedChange={() => resolve.toggleIndex(idx)}
                      />
                      <span className="min-w-0 flex-1 whitespace-pre-wrap wrap-anywhere">
                        <span className="mr-1.5 text-muted-foreground">
                          {formatMessage(workbenchText.outboxBubbleIndex, { index: idx + 1 })}
                        </span>
                        {preview}
                      </span>
                    </label>
                  );
                })}
              </div>
            </div>
          )}

          <div className="flex flex-wrap items-center justify-end gap-2">
            <Button
              type="button"
              size="sm"
              variant="outline"
              loading={resolve.isPending && resolve.pendingKind === "mark_resolved"}
              disabled={resolve.isPending}
              onClick={() => resolve.submit("mark_resolved")}
            >
              <CheckCircle2 className="size-3.5" aria-hidden />
              {workbenchText.outboxMarkResolvedBtn}
            </Button>
            <Button
              type="button"
              size="sm"
              loading={resolve.isPending && resolve.pendingKind === "create_remaining_draft"}
              disabled={resolve.isPending || resolve.selectedIndexes.length === 0}
              onClick={() => resolve.submit("create_remaining_draft")}
            >
              <Plus className="size-3.5" aria-hidden />
              {workbenchText.outboxCreateRemainingBtn}
              {resolve.selectedIndexes.length > 0 ? ` (${resolve.selectedIndexes.length})` : ""}
            </Button>
          </div>
        </section>
      )}

      {isResolvedAlready && (
        <div className="flex items-center gap-2 rounded-card border border-success/40 bg-success-soft px-3.5 py-2.5 text-xs text-foreground">
          <CheckCircle2 className="size-4 shrink-0 text-success" aria-hidden />
          <span>
            {formatMessage(workbenchText.outboxResolvedNotice, {
              action:
                task.resolveAction === "create_remaining_draft"
                  ? workbenchText.outboxResolvedActionDraft
                  : workbenchText.outboxResolvedActionDone,
            })}
            {task.resolveNote ? ` · ${task.resolveNote}` : ""}
          </span>
          {task.resolveDraftID && ctrl.onOpenOutbox && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="ml-auto h-6 px-2 text-xs"
              onClick={() => ctrl.onOpenOutbox?.(task.resolveDraftID!)}
            >
              {workbenchText.outboxViewNewDraft}
            </Button>
          )}
        </div>
      )}

      {multiCandidate && (
        <div
          role={isDraft ? "radiogroup" : undefined}
          aria-label={workbenchText.outboxCandidatesAria}
          data-outbox-candidate-switcher=""
          className="flex flex-wrap items-center gap-2.5"
        >
          <div className="inline-flex items-center gap-0.5 rounded-card bg-seg-track p-0.5">
            {candidates.map((c, idx) => {
              const pos = c.position ?? idx;
              const active = isDraft
                ? draft.selectedCandidate === pos
                : task.selectedCandidate === pos || (task.selectedCandidate == null && idx === 0);
              const label = formatMessage(
                c.authorKind === "principal" ? workbenchText.outboxCandidateEdited : workbenchText.outboxCandidateGenerated,
                { index: idx + 1 },
              );
              return (
                <button
                  key={pos}
                  type="button"
                  role={isDraft ? "radio" : undefined}
                  aria-checked={isDraft ? active : undefined}
                  disabled={!isDraft || ctrl.isApproving || draft.creatingCandidate}
                  onClick={() => isDraft && editor.selectCandidate(pos)}
                  className={cn(
                    "h-[26px] rounded-control px-3 text-[12.5px] whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    active ? "bg-background font-medium text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  <span className="font-semibold">{label}</span>
                  {c.rationale && <span className="text-muted-foreground"> · {c.rationale}</span>}
                </button>
              );
            })}
          </div>
          {isDraft && (
            <span className="text-xs text-muted-foreground">{workbenchText.outboxCandidateSelectHint}</span>
          )}
        </div>
      )}

      {isDraft && draft.selectedCandidate === undefined && candidates.length > 0 && (
        <p role="alert" className="text-xs text-warning">
          {outboxText.chooseACandidate}
        </p>
      )}

      {isDraft && ctrl.editCandidateMismatch && (
        <p role="status" className="text-xs text-warning">
          {workbenchText.outboxWorkingMismatchNotice}
        </p>
      )}

      {isDraft && isMultiTarget && (
        <div
          role="status"
          data-multi-target-c8-notice=""
          className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2 text-xs text-foreground"
        >
          <span>{workbenchText.outboxSingleTargetOnlyNotice}</span>
          {ctrl.multiTargetBlockedByCandidate && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-6 px-2 text-xs"
              disabled={ctrl.isApproving || draft.creatingCandidate}
              onClick={() => editor.enterEdit(true)}
            >
              {workbenchText.outboxStripMetaAndEdit}
            </Button>
          )}
        </div>
      )}

      <section
        aria-label={workbenchText.outboxMessagesAria}
        data-outbox-canvas=""
        className="flex flex-col gap-2.5 rounded-[12px] bg-sidebar px-5 py-4"
      >
        <OriginalMessageCapsule task={task} />

        <div className="mt-0.5 flex items-center justify-end gap-1.5 text-[11.5px] text-muted-foreground">
          <span>
            {isDraft ? formatMessage(workbenchText.outboxDraftCanvasHint, { name: sender.name }) : sender.name}
          </span>
          <OutboxSenderAvatar sender={sender} size="xs" />
        </div>

        {isDraft && draft.addingCandidate ? (
          <form
            data-outbox-bubble-editor=""
            className="grid gap-3"
            onSubmit={(e) => {
              e.preventDefault();
              void editor.submitEdit();
            }}
          >
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
              <div className="flex items-center gap-2">
                <span className="font-medium text-foreground">{workbenchText.outboxEditingDraft}</span>
                <span>{formatMessage(workbenchText.outboxEditingCountHint, { count: draft.workingContents.length, alt: altKeyLabel() })}</span>
                {draft.savingCandidate && (
                  <span className="inline-flex items-center gap-1">
                    <Loader2 className="size-3 animate-spin" aria-hidden />
                    {workbenchText.outboxSavingEllipsis}
                  </span>
                )}
              </div>
              {draft.selectedCandidate !== undefined && multiCandidate && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="h-6 px-2 text-xs"
                  disabled={editorLocked}
                  onClick={() => {
                    const current = candidates.find((c) => c.position === draft.selectedCandidate);
                    if (current?.contents?.length) {
                      const copied = current.contents.map(cloneContentItem);
                      editor.mutateBubble(() => copied);
                    }
                  }}
                >
                  <Copy className="size-3" aria-hidden />
                  {outboxText.copyFromSelected}
                </Button>
              )}
            </div>

            <div className="grid gap-2.5">
              {draft.workingContents.map((item, idx) => (
                <div
                  key={idx}
                  data-bubble-editor-item={idx}
                  className="ml-auto grid w-full max-w-[520px] gap-2 rounded-[16px_16px_6px_16px] border-[1.5px] border-primary bg-background p-3 shadow-xs"
                  onKeyDown={(e) => {
                    if (editorLocked) return;
                    if (e.altKey && !e.metaKey && !e.ctrlKey && e.key === "ArrowUp") {
                      e.preventDefault();
                      editor.moveBubble(idx, -1);
                    } else if (e.altKey && !e.metaKey && !e.ctrlKey && e.key === "ArrowDown") {
                      e.preventDefault();
                      editor.moveBubble(idx, 1);
                    }
                  }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[11px] font-medium text-muted-foreground tabular">
                      {formatMessage(workbenchText.outboxBubbleIndex, { index: idx + 1 })}
                    </span>
                    <div className="flex items-center gap-0.5">
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={formatMessage(workbenchText.outboxMoveBubbleUpAria, { index: idx + 1 })}
                        disabled={editorLocked || idx === 0}
                        onClick={() => editor.moveBubble(idx, -1)}
                      >
                        <ArrowUp className="size-3.5" />
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={formatMessage(workbenchText.outboxMoveBubbleDownAria, { index: idx + 1 })}
                        disabled={editorLocked || idx === draft.workingContents.length - 1}
                        onClick={() => editor.moveBubble(idx, 1)}
                      >
                        <ArrowDown className="size-3.5" />
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={formatMessage(workbenchText.outboxDeleteBubbleAria, { index: idx + 1 })}
                        disabled={editorLocked || draft.workingContents.length <= 1}
                        onClick={() => editor.removeBubble(idx)}
                      >
                        <Trash2 className="size-3.5 text-destructive" />
                      </Button>
                    </div>
                  </div>

                  {item.replyToMessageID && !isMultiTarget && (
                    <div className="flex items-center justify-between gap-2 rounded-control border-l-2 border-input bg-muted/50 px-2 py-1 text-xs">
                      <span className="inline-flex min-w-0 items-center gap-1.5 text-muted-foreground">
                        <Quote className="size-3 shrink-0" aria-hidden />
                        <span className="truncate">
                          {formatMessage(workbenchText.outboxReplyQuote, { id: item.replyToMessageID })}
                        </span>
                      </span>
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        className="h-6 px-2 text-xs"
                        disabled={editorLocked}
                        onClick={() =>
                          editor.mutateBubble((list) =>
                            list.map((entry, i) =>
                              i === idx ? { ...entry, replyToMessageID: undefined } : entry,
                            ),
                          )
                        }
                      >
                        {workbenchText.outboxRemoveQuote}
                      </Button>
                    </div>
                  )}

                  {item.mentions && item.mentions.length > 0 && !isMultiTarget && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      {item.mentions.map((mention, mIdx) => {
                        const mentionName = mention.all
                          ? workbenchText.outboxMentionAll
                          : mention.name || mention.contactID || workbenchText.outboxMentionMember;
                        return (
                          <span
                            key={`${mention.contactID ?? mention.name ?? mIdx}`}
                            className="inline-flex items-center gap-1 rounded-pill bg-primary-soft px-2 py-0.5 text-xs text-foreground"
                          >
                            <span>@{mentionName}</span>
                            <button
                              type="button"
                              aria-label={formatMessage(workbenchText.outboxRemoveMentionAria, { name: mentionName })}
                              disabled={editorLocked}
                              onClick={() =>
                                editor.mutateBubble((list) =>
                                  list.map((entry, i) =>
                                    i === idx
                                      ? {
                                          ...entry,
                                          mentions: (entry.mentions ?? []).filter((_, mi) => mi !== mIdx),
                                        }
                                      : entry,
                                  ),
                                )
                              }
                              className="rounded-full p-0.5 text-muted-foreground hover:text-destructive"
                            >
                              <X className="size-3" />
                            </button>
                          </span>
                        );
                      })}
                    </div>
                  )}

                  <MediaItemPreview item={item} />

                  {(item.type === "text" || item.type === "mixed" || item.content !== undefined) && (
                    <Field
                      label={idx === 0 ? outboxText.textContent : `${outboxText.textContent} #${idx + 1}`}
                      required={idx === 0 && !(item.media?.length)}
                    >
                      {(p) => (
                        <Textarea
                          {...p}
                          rows={3}
                          disabled={editorLocked}
                          value={item.content ?? ""}
                          onChange={(e) => {
                            const val = e.target.value;
                            editor.mutateBubble((list) =>
                              list.map((entry, i) => (i === idx ? { ...entry, content: val } : entry)),
                            );
                          }}
                        />
                      )}
                    </Field>
                  )}
                </div>
              ))}
            </div>

            <div className="ml-auto flex w-full max-w-[520px] flex-wrap items-center justify-between gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={editorLocked}
                onClick={editor.addTextBubble}
                className="rounded-pill border-dashed"
              >
                <Plus className="size-3.5" aria-hidden />
                {workbenchText.outboxAddMessage}
              </Button>
              <div className="flex items-center gap-1.5">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  loading={draft.cancelingEdit}
                  disabled={editorLocked || draft.cancelingEdit}
                  onClick={() => void editor.cancelEdit()}
                >
                  {draft.workingCandidate ? workbenchText.outboxCancelAndRestore : outboxText.cancel}
                </Button>
                <Button
                  type="submit"
                  size="sm"
                  loading={draft.creatingCandidate || draft.savingCandidate}
                  disabled={editorLocked || draft.cancelingEdit || ctrl.normalizedWorking.length === 0}
                >
                  {workbenchText.outboxDoneEditing}
                </Button>
              </div>
            </div>
          </form>
        ) : isDraft ? (
          <>
            <ol data-outbox-bubbles="" className="flex flex-col gap-2">
              {displayContents.length === 0 ? (
                <li className="text-right text-xs text-muted-foreground">{outboxText.noTextContent}</li>
              ) : (
                displayContents.map((item, idx) => (
                  <li key={idx} data-outbox-bubble={idx} className="flex items-start justify-end gap-1.5">
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={formatMessage(workbenchText.outboxEditBubbleAria, { index: idx + 1 })}
                      title={workbenchText.outboxEditMessage}
                      disabled={ctrl.isApproving || draft.creatingCandidate}
                      onClick={() => editor.enterEdit(false)}
                      className="mt-1 size-6 text-faint hover:text-foreground"
                    >
                      <Pencil className="size-3" />
                    </Button>
                    <button
                      type="button"
                      disabled={ctrl.isApproving || draft.creatingCandidate}
                      onClick={() => editor.enterEdit(false)}
                      className="flex max-w-[500px] cursor-text flex-col gap-1.5 rounded-[16px_16px_6px_16px] border border-dashed border-input bg-background px-3.5 py-2.5 text-left text-[13px] leading-relaxed text-foreground transition-colors hover:border-ring outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      {item.replyToMessageID && (
                        <span
                          className={cn(
                            "inline-flex max-w-full items-center gap-1.5 rounded-control bg-muted/60 px-2 py-0.5 text-xs text-muted-foreground",
                            isMultiTarget && "line-through opacity-60",
                          )}
                        >
                          <Quote className="size-3 shrink-0" aria-hidden />
                          <span className="truncate">
                            {formatMessage(workbenchText.outboxReplyQuote, { id: item.replyToMessageID })}
                          </span>
                        </span>
                      )}
                      {item.mentions && item.mentions.length > 0 && (
                        <span className="flex flex-wrap gap-1">
                          {item.mentions.map((mention, mIdx) => (
                            <span
                              key={`${mention.contactID ?? mention.name ?? mIdx}`}
                              className={cn(
                                "inline-flex items-center rounded-pill bg-primary-soft px-2 py-0.5 text-[11px] font-medium text-foreground",
                                isMultiTarget && "line-through opacity-60",
                              )}
                            >
                              @{mention.all ? workbenchText.outboxMentionAll : mention.name || mention.contactID || workbenchText.outboxMentionMember}
                            </span>
                          ))}
                        </span>
                      )}
                      <MediaItemPreview item={item} />
                      {item.content ? (
                        <span className="whitespace-pre-wrap wrap-anywhere">{item.content}</span>
                      ) : item.type === "text" && !(item.media?.length) ? (
                        <span className="text-xs text-muted-foreground">{outboxText.noTextContent}</span>
                      ) : null}
                    </button>
                  </li>
                ))
              )}
            </ol>
            <div className="flex justify-end pt-0.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                loading={draft.creatingCandidate}
                disabled={ctrl.isApproving || draft.creatingCandidate}
                onClick={() => editor.enterEdit(false)}
                className="rounded-pill border-dashed"
              >
                <Pencil className="size-3" aria-hidden />
                <span>{workbenchText.outboxEditMessage}</span>
              </Button>
            </div>
          </>
        ) : (
          <>
            <ol data-outbox-bubbles="" className="flex flex-col gap-2">
              {displayContents.length === 0 ? (
                <li className="text-right text-xs text-muted-foreground">{outboxText.noTextContent}</li>
              ) : (
                displayContents.map((item, idx) => (
                  <li key={idx} data-outbox-bubble={idx} className="flex justify-end">
                    <div className="flex max-w-[500px] flex-col gap-1.5 rounded-[16px_16px_6px_16px] bg-primary px-3.5 py-2.5 text-[13px] leading-relaxed text-primary-foreground">
                      {item.replyToMessageID && (
                        <div className="flex items-center gap-1.5 rounded-control bg-background/10 px-2.5 py-1 text-xs opacity-85">
                          <Quote className="size-3 shrink-0" aria-hidden />
                          <span className="truncate">
                            {formatMessage(workbenchText.outboxReplyQuote, { id: item.replyToMessageID })}
                          </span>
                        </div>
                      )}
                      {item.mentions && item.mentions.length > 0 && (
                        <div className="flex flex-wrap gap-1">
                          {item.mentions.map((mention, mIdx) => (
                            <span
                              key={`${mention.contactID ?? mention.name ?? mIdx}`}
                              className="inline-flex items-center rounded-pill bg-background/15 px-2 py-0.5 text-[11px] font-medium"
                            >
                              @{mention.all ? workbenchText.outboxMentionAll : mention.name || mention.contactID || workbenchText.outboxMentionMember}
                            </span>
                          ))}
                        </div>
                      )}
                      <MediaItemPreview item={item} inverted />
                      {item.content ? (
                        <div className="whitespace-pre-wrap wrap-anywhere">{item.content}</div>
                      ) : item.type === "text" && !(item.media?.length) ? (
                        <div className="text-xs opacity-75">{outboxText.noTextContent}</div>
                      ) : null}
                    </div>
                  </li>
                ))
              )}
            </ol>
            <div className="flex flex-wrap items-center justify-end gap-2 text-right text-[11px] text-muted-foreground tabular">
              {singleTargetRewritten && (
                <Badge tone="neutral" data-outbox-hook-rewritten="" className="px-1.5 py-0 text-[10px]">
                  {workbenchText.outboxRewrittenByHook}
                </Badge>
              )}
              <span>
                {task.status === "scheduled" && task.scheduledAt
                  ? formatMessage(workbenchText.outboxScheduledSendSub, { time: formatDateTime(task.scheduledAt) })
                  : formatDateTime(task.updatedAt || task.createdAt)}
              </span>
            </div>
          </>
        )}
      </section>

      {isDraft && (
        <section aria-label={workbenchText.outboxSendToHeading} className="flex flex-col gap-1.5">
          <div className="flex items-baseline justify-between">
            <h3 className="m-0 text-xs font-semibold text-foreground">{workbenchText.outboxSendToHeading}</h3>
            <span className="text-xs text-muted-foreground tabular">
              {formatMessage(outboxText.selectedTargetsSummary, {
                selected: keptTargets.length,
                total: targets.length,
              })}
            </span>
          </div>
          {targets.length === 0 ? (
            <p className="text-xs text-muted-foreground">{outboxText.noTargetsToSend}</p>
          ) : (
            <div className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card">
              {targets.map((t) => {
                const pos = t.position ?? 0;
                const checked = !draft.excludedTargets.includes(pos);
                const isOrigin =
                  Boolean(task.trigger?.channelID) &&
                  t.channelID === task.trigger?.channelID &&
                  t.sessionID === task.trigger?.sessionID;
                return (
                  <label
                    key={pos}
                    className="flex cursor-pointer items-center gap-2.5 px-3 py-2.5 text-sm hover:bg-hover"
                  >
                    <Checkbox
                      checked={checked}
                      disabled={ctrl.isApproving}
                      onCheckedChange={() => editor.toggleExcludedTarget(pos)}
                    />
                    <div className="min-w-0 flex-1">
                      <OutboxTargetLabel target={t} showOfflineDetail />
                    </div>
                    {isOrigin && (
                      <span className="shrink-0 rounded-chip bg-muted px-1.5 py-0.5 text-[11px] text-sidebar-foreground">
                        {workbenchText.outboxTriggerSessionBadge}
                      </span>
                    )}
                  </label>
                );
              })}
            </div>
          )}
          {targets.length > 0 && keptTargets.length === 0 && (
            <p role="alert" className="text-xs text-destructive">
              {outboxText.keepAtLeastOneTarget}
            </p>
          )}
        </section>
      )}

      {showDeliveryTable && (
        <section aria-label={workbenchText.outboxDeliveryDetailsHeading} className="flex flex-col gap-1.5">
          <div className="flex items-baseline justify-between">
            <h3 className="m-0 text-xs font-semibold text-foreground">{workbenchText.outboxDeliveryDetailsHeading}</h3>
            <span className="text-xs text-muted-foreground tabular">{outboxProgress(task)}</span>
          </div>
          <TargetResultsList
            targets={targets}
            selectedContents={
              task.selectedCandidate !== undefined && task.selectedCandidate !== null
                ? candidates.find((c) => c.position === task.selectedCandidate)?.contents
                : undefined
            }
          />
        </section>
      )}

      <footer className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
        {task.createdAt && <span>{formatMessage(workbenchText.outboxCreatedAt, { time: formatDateTime(task.createdAt) })}</span>}
        {task.reason && <span>· {task.reason}</span>}
        {task.runID && (
          <Link
            to="/runs/$runID"
            params={{ runID: task.runID }}
            className="inline-flex items-center gap-0.5 font-medium text-foreground underline-offset-2 hover:underline"
          >
            <span>{workbenchText.outboxViewInRuns}</span>
            <ArrowUpRight aria-hidden className="size-3" />
          </Link>
        )}
      </footer>
    </article>
  );
}
