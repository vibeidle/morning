import { Pin, RotateCcw } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import type { Message } from "@/lib/api";
import { durationText, payloadOf, type EventActor, type SystemEvent } from "@/lib/message-payload";
import { formatDateTime } from "@/lib/utils";

function actorName(actor?: EventActor): string {
  return actor?.name?.trim() || actor?.id?.trim() || "";
}

function targetsList(targets?: readonly EventActor[]): string {
  if (!targets || targets.length === 0) return "";
  return targets
    .map((t) => actorName(t))
    .filter(Boolean)
    .join(", ");
}

function formatSystemEvent(event: SystemEvent): string | undefined {
  const actor = actorName(event.actor);
  const targets = targetsList(event.targets);
  const title = event.title?.trim() ?? "";
  const duration = durationText(event.durationMs);

  switch (event.kind) {
    case "member_joined":
      if (targets) {
        return actor
          ? formatMessage(conversationText.eventInvited, { actor, targets })
          : formatMessage(conversationText.eventInvitedAnon, { targets });
      }
      return actor
        ? formatMessage(conversationText.eventJoined, { actor })
        : conversationText.eventJoinedAnon;
    case "member_left":
      return actor
        ? formatMessage(conversationText.eventLeft, { actor })
        : conversationText.eventLeftAnon;
    case "member_removed":
      if (!targets) {
        return actor
          ? formatMessage(conversationText.eventLeft, { actor })
          : conversationText.eventLeftAnon;
      }
      return actor
        ? formatMessage(conversationText.eventRemoved, { actor, targets })
        : formatMessage(conversationText.eventRemovedAnon, { targets });
    case "title_changed":
      if (!title) return undefined;
      return actor
        ? formatMessage(conversationText.eventTitleChanged, { actor, title })
        : formatMessage(conversationText.eventTitleChangedAnon, { title });
    case "photo_changed":
      return actor
        ? formatMessage(conversationText.eventPhotoChanged, { actor })
        : conversationText.eventPhotoChangedAnon;
    case "photo_removed":
      return actor
        ? formatMessage(conversationText.eventPhotoRemoved, { actor })
        : conversationText.eventPhotoRemovedAnon;
    case "message_pinned":
      return actor
        ? formatMessage(conversationText.eventMessagePinned, { actor })
        : conversationText.eventMessagePinnedAnon;
    case "announcement_updated":
      return actor
        ? formatMessage(conversationText.eventAnnouncementUpdated, { actor })
        : conversationText.eventAnnouncementUpdatedAnon;
    case "group_created":
      if (!title) return undefined;
      return actor
        ? formatMessage(conversationText.eventGroupCreated, { actor, title })
        : formatMessage(conversationText.eventGroupCreatedAnon, { title });
    case "call_started":
      return actor
        ? formatMessage(conversationText.eventCallStarted, { actor })
        : conversationText.eventCallStartedAnon;
    case "call_ended":
      return duration
        ? formatMessage(conversationText.eventCallEnded, { duration })
        : conversationText.eventCallEndedNoDuration;
    case "ttl_changed":
      if (duration) {
        return actor
          ? formatMessage(conversationText.eventTtlEnabled, { actor, duration })
          : formatMessage(conversationText.eventTtlEnabledAnon, { duration });
      }
      return actor
        ? formatMessage(conversationText.eventTtlDisabled, { actor })
        : conversationText.eventTtlDisabledAnon;
    case "custom":
    default:
      return undefined;
  }
}

/**
 * SystemLine renders centered system events and recall pills, localizing known event.kind
 * values while falling back cleanly to message.content for custom or unknown events.
 */
export function SystemLine({
  message,
  onJumpToMessage,
}: {
  message: Message;
  onJumpToMessage?: (messageID: string, time?: string) => void;
}) {
  useLocale();
  const payload = payloadOf(message.payload);
  const isRecallType = message.type === "recall";
  const isRecalledFlag = Boolean(payload.meta?.recalled);
  const isRecall = isRecallType || isRecalledFlag;
  const event = payload.event;
  const localizedEvent = !isRecall && event ? formatSystemEvent(event) : undefined;
  const recallFallback = message.senderName
    ? formatMessage(conversationText.recalledBy, { sender: message.senderName })
    : conversationText.recalled;
  const text = isRecall
    ? isRecallType && message.content
      ? message.content
      : recallFallback
    : localizedEvent || message.content || messageText.systemMessage;

  const canJump = Boolean(event?.kind === "message_pinned" && event.messageID && onJumpToMessage);
  const timeTitle = formatDateTime(message.time, true);

  return (
    <div className="my-2.5 flex justify-center px-4">
      {canJump && event?.messageID && onJumpToMessage ? (
        <button
          type="button"
          onClick={() => onJumpToMessage(event.messageID!)}
          title={timeTitle}
          className="inline-flex max-w-[85%] items-center gap-1.5 rounded-pill bg-muted px-3 py-1 text-center text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none wrap-anywhere"
        >
          <Pin className="size-3 shrink-0" aria-hidden />
          <span>{text}</span>
          {event.title && <span className="max-w-40 truncate text-foreground/80">· {event.title}</span>}
        </button>
      ) : (
        <p
          className="inline-flex max-w-[85%] items-center gap-1.5 rounded-pill bg-muted px-3 py-1 text-center text-xs text-muted-foreground wrap-anywhere"
          title={timeTitle}
        >
          {isRecall && <RotateCcw className="size-3 shrink-0" aria-hidden />}
          <span>{text}</span>
        </p>
      )}
    </div>
  );
}
