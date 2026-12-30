import { AlertCircle, Check, CheckCheck, Clock, Pin } from "lucide-react";
import { memo, useState, type MouseEvent, type ReactNode } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { messageText } from "@/locales/message";
import { SourceAvatar } from "@/components/source-avatar";
import { Avatar } from "@/components/ui/display";
import type { Message } from "@/lib/api";
import { payloadOf, type Contact, type DeliveryStatus, type Quote } from "@/lib/message-payload";
import { isNoticeMessage, type EnrichedMedia } from "@/lib/timeline";
import { cn, formatDateTime, formatRelative, mediaHref, parseTime } from "@/lib/utils";
import { MessageBody } from "./message-body";
import { MessageToolbar, type MessageMenuActionItem } from "./message-toolbar";
import { SenderPopover } from "./sender-popover";
import { SystemLine } from "./widgets/system-line";

function formatShortClock(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  return `${String(dt.getHours()).padStart(2, "0")}:${String(dt.getMinutes()).padStart(2, "0")}`;
}

function DeliveryMark({ delivery }: { delivery?: DeliveryStatus }) {
  useLocale();
  if (!delivery) return null;
  if (delivery === "sending") {
    return (
      <span title={conversationText.deliverySending} aria-label={conversationText.deliverySending} className="inline-flex text-muted-foreground">
        <Clock className="size-3" aria-hidden />
      </span>
    );
  }
  if (delivery === "sent") {
    return (
      <span title={conversationText.deliverySent} aria-label={conversationText.deliverySent} className="inline-flex text-muted-foreground">
        <Check className="size-3" aria-hidden />
      </span>
    );
  }
  if (delivery === "delivered") {
    return (
      <span title={conversationText.deliveryDelivered} aria-label={conversationText.deliveryDelivered} className="inline-flex text-muted-foreground">
        <CheckCheck className="size-3" aria-hidden />
      </span>
    );
  }
  if (delivery === "read") {
    return (
      <span title={conversationText.deliveryRead} aria-label={conversationText.deliveryRead} className="inline-flex text-primary">
        <CheckCheck className="size-3" aria-hidden />
      </span>
    );
  }
  return (
    <span
      title={conversationText.deliveryFailed}
      aria-label={conversationText.deliveryFailed}
      className="inline-flex h-[18px] items-center gap-0.5 rounded-chip bg-destructive px-1.5 text-[11px] font-medium text-destructive-foreground"
    >
      <AlertCircle className="size-2.5" aria-hidden />
      <span>{conversationText.deliveryFailed}</span>
    </span>
  );
}

export type MessageRowProps = {
  message: Message;
  albumMessages?: readonly Message[];
  albumMedia?: readonly EnrichedMedia[];
  replyMessage?: Message;
  mine?: boolean;
  markdown?: boolean;
  compact?: boolean;
  timeFormat?: "clock" | "relative";
  extra?: ReactNode;
  avatars?: boolean;
  readOnly?: boolean;
  highlighted?: boolean;
  highlightExcerpt?: string;
  selectMode?: boolean;
  selected?: boolean;
  onToggleSelect?: (messageID: string, shiftKey: boolean) => void;
  onEnterSelectMode?: (message: Message) => void;
  onReply?: (message: Message) => void;
  onViewEvents?: (message: Message) => void;
  onJumpToQuote?: (quote: Quote) => void;
  onJumpToMessage?: (messageID: string, time?: string) => void;
  onFilterBySender?: (senderID: string, senderName: string) => void;
  onViewInDirectory?: (senderID: string) => void;
  onSelectContact?: (contact: Contact) => void;
  onMentionClick?: (contactID: string) => void;
  onOpenThread?: (message: Message) => void;
  onOpenComments?: (sessionID: string, messageID?: string) => void;
  pluginActions?: readonly MessageMenuActionItem[];
  onInvokePluginAction?: (actionKey: string, message: Message) => void;
  memberTitle?: string;
  contactHandle?: string;
  groupID?: string;
};

/**
 * MessageRow renders one left-aligned flat-stream IM row (or centered system/recall notice),
 * matching the approved Conversation View v2 prototype.
 */
export const MessageRow = memo(function MessageRow({
  message,
  albumMessages,
  albumMedia,
  replyMessage,
  mine,
  markdown,
  compact,
  timeFormat = "relative",
  extra,
  avatars,
  readOnly,
  highlighted,
  highlightExcerpt,
  selectMode,
  selected,
  onToggleSelect,
  onEnterSelectMode,
  onReply,
  onViewEvents,
  onJumpToQuote,
  onJumpToMessage,
  onFilterBySender,
  onViewInDirectory,
  onSelectContact,
  onMentionClick,
  onOpenThread,
  onOpenComments,
  pluginActions,
  onInvokePluginAction,
  memberTitle,
  contactHandle,
  groupID,
}: MessageRowProps) {
  useLocale();
  const [menuOpen, setMenuOpen] = useState(false);

  const payload = payloadOf(message.payload);
  if (isNoticeMessage(message) || payload.meta?.recalled) {
    return <SystemLine message={message} onJumpToMessage={onJumpToMessage} />;
  }

  const self = mine ?? Boolean(message.isSelf);
  const sender = payload.sender;
  const displayName = message.senderName || message.senderID || messageText.unknownSender;
  const handle = sender?.handle || contactHandle;
  const roleBadge =
    sender?.title ||
    memberTitle ||
    (sender?.role === "owner"
      ? conversationText.roleOwner
      : sender?.role === "admin"
        ? conversationText.roleAdmin
        : undefined);
  const customAvatarHref = mediaHref(sender?.avatar);
  const shortClock = formatShortClock(message.time);
  const displayTime = timeFormat === "clock" ? shortClock || formatRelative(message.time) : formatRelative(message.time);
  const fullTimeTitle = formatDateTime(message.time, true);

  const hasPluginActions = Boolean(pluginActions && pluginActions.length > 0 && onInvokePluginAction);
  const canViewEvents = Boolean(onViewEvents && message.id);
  const hasActions =
    !readOnly &&
    !selectMode &&
    Boolean(onReply || message.content || onEnterSelectMode || hasPluginActions || canViewEvents);

  const handleRowClick = (e: MouseEvent<HTMLDivElement>) => {
    if (!selectMode || !onToggleSelect) return;
    const target = e.target as HTMLElement | null;
    if (target?.closest("a, button, input, video, audio")) return;
    onToggleSelect(message.id, e.shiftKey);
  };

  const avatarEl = customAvatarHref ? (
    <img
      src={customAvatarHref}
      alt={displayName}
      referrerPolicy="no-referrer"
      className="size-8 rounded-full border object-cover"
    />
  ) : avatars && message.channelID && message.senderID ? (
    <SourceAvatar
      channelID={message.channelID}
      contactID={message.senderID}
      name={displayName}
      id={message.senderID}
      size={32}
    />
  ) : (
    <Avatar name={displayName} id={message.senderID} size={32} />
  );

  return (
    <div
      onClick={handleRowClick}
      className={cn(
        "group group/row relative flex items-start gap-3 px-3 transition-colors docked:px-6",
        compact ? "pt-0.5 pb-[3px]" : "pt-2 pb-[3px]",
        selectMode && "cursor-pointer",
        selected ? "bg-selected" : highlighted ? "conv-row-flash" : "hover:bg-hover/60",
      )}
    >
      {selectMode && (
        <div className="flex shrink-0 items-center pt-1">
          <input
            type="checkbox"
            checked={Boolean(selected)}
            aria-label={conversationText.selectRow}
            onChange={() => undefined}
            onClick={(e) => {
              e.stopPropagation();
              onToggleSelect?.(message.id, e.shiftKey);
            }}
            className="size-4 cursor-pointer rounded-chip border-input accent-primary"
          />
        </div>
      )}

      <div className="flex w-8 shrink-0 justify-center pt-0.5">
        {compact ? (
          <time
            dateTime={message.time}
            title={fullTimeTitle}
            className="pt-0.5 text-[11px] text-muted-foreground opacity-0 transition-opacity tabular group-hover/row:opacity-100 group-has-[:focus-visible]/row:opacity-100"
          >
            {shortClock}
          </time>
        ) : !readOnly && message.senderID ? (
          <SenderPopover
            channelID={message.channelID}
            groupID={groupID}
            senderID={message.senderID}
            senderName={message.senderName}
            sender={sender}
            avatars={avatars}
            extraTitle={memberTitle}
            extraHandle={contactHandle}
            onFilterBySender={onFilterBySender}
            onViewInDirectory={onViewInDirectory}
          >
            <button
              type="button"
              aria-label={displayName}
              className="rounded-full outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              {avatarEl}
            </button>
          </SenderPopover>
        ) : (
          avatarEl
        )}
      </div>

      <div className="grid min-w-0 flex-1 gap-1">
        {!compact && (
          <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
            {!readOnly && message.senderID ? (
              <SenderPopover
                channelID={message.channelID}
                groupID={groupID}
                senderID={message.senderID}
                senderName={message.senderName}
                sender={sender}
                avatars={avatars}
                extraTitle={memberTitle}
                extraHandle={contactHandle}
                onFilterBySender={onFilterBySender}
                onViewInDirectory={onViewInDirectory}
              >
                <button
                  type="button"
                  className="max-w-52 truncate text-sm font-medium text-foreground hover:underline focus-visible:ring-2 focus-visible:ring-ring rounded-chip outline-none"
                >
                  {displayName}
                </button>
              </SenderPopover>
            ) : (
              <span className="max-w-52 truncate text-sm font-medium text-foreground">{displayName}</span>
            )}

            {handle && <span className="max-w-36 truncate text-xs text-muted-foreground">{handle}</span>}

            {self && (
              <span className="inline-flex h-[18px] items-center rounded-chip bg-muted px-1.5 text-[11px] font-medium leading-none text-muted-foreground">
                {conversationText.you}
              </span>
            )}

            {sender?.bot && (
              <span className="inline-flex h-[18px] items-center rounded-chip bg-muted px-1.5 text-[11px] font-medium leading-none text-muted-foreground">
                {conversationText.bot}
              </span>
            )}

            {roleBadge && (
              <span className="inline-flex h-[18px] items-center rounded-chip bg-muted px-1.5 text-[11px] font-medium leading-none text-muted-foreground">
                {roleBadge}
              </span>
            )}

            <time dateTime={message.time} title={fullTimeTitle} className="text-xs text-muted-foreground tabular">
              {displayTime}
            </time>

            {payload.meta?.editedAt && (
              <span
                title={formatDateTime(payload.meta.editedAt, true)}
                className="text-xs text-muted-foreground"
              >
                {conversationText.edited}
              </span>
            )}

            {payload.meta?.pinned && (
              <span
                title={conversationText.pinned}
                aria-label={conversationText.pinned}
                className="inline-flex items-center text-muted-foreground"
              >
                <Pin className="size-3" aria-hidden />
              </span>
            )}

            {self && <DeliveryMark delivery={payload.meta?.delivery} />}
          </div>
        )}

        <MessageBody
          message={message}
          albumMessages={albumMessages}
          albumMedia={albumMedia}
          markdown={markdown}
          highlightExcerpt={highlightExcerpt}
          onJumpToQuote={onJumpToQuote}
          onJumpToMessage={onJumpToMessage}
          onSelectContact={onSelectContact}
          onMentionClick={onMentionClick}
          onOpenThread={onOpenThread}
          onOpenComments={onOpenComments}
        />

        {extra}
      </div>

      {hasActions && (
        <div
          data-message-toolbar=""
          className={cn(
            "absolute right-3 transition-opacity duration-100 docked:right-6",
            compact ? "top-0.5" : "top-1",
            menuOpen
              ? "pointer-events-auto z-20 opacity-100"
              : "pointer-events-none z-10 opacity-0 group-hover/row:pointer-events-auto group-hover/row:opacity-100 has-[:focus-visible]:pointer-events-auto has-[:focus-visible]:opacity-100",
          )}
        >
          <MessageToolbar
            message={message}
            replyMessage={replyMessage}
            copyContent={replyMessage?.content ?? message.content}
            menuOpen={menuOpen}
            onMenuOpenChange={setMenuOpen}
            onReply={onReply}
            onSelectMode={onEnterSelectMode}
            onViewEvents={onViewEvents}
            pluginActions={pluginActions}
            onInvokePluginAction={onInvokePluginAction}
          />
        </div>
      )}
    </div>
  );
});
