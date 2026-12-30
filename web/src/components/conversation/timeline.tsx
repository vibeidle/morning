import { memo, useCallback, useRef, type ReactNode } from "react";
import { useLocale } from "@/locales/runtime";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import type { Message } from "@/lib/api";
import type { Contact, Quote } from "@/lib/message-payload";
import { replyTargetOfRow, type TimelineRow } from "@/lib/timeline";
import { formatCalendarDay } from "@/lib/utils";
import { MessageRow } from "./message-row";
import type { MessageMenuActionItem } from "./message-toolbar";

function DayDivider({ time }: { time?: string }) {
  const label = formatCalendarDay(time);
  if (!label) return null;
  return (
    <div className="my-2 flex justify-center px-4 docked:px-6" role="separator">
      <span className="shrink-0 rounded-[10px] bg-background px-2.5 py-0.5 text-[11px] font-medium text-muted-foreground ring-1 ring-border-subtle tabular">
        {label}
      </span>
    </div>
  );
}

function UnreadDivider() {
  useLocale();
  return (
    <div className="my-3 flex items-center gap-3 px-4 docked:px-6" role="separator">
      <span className="h-px flex-1 bg-primary/40" />
      <span className="shrink-0 rounded-pill bg-primary-soft px-2.5 py-0.5 text-[11px] font-medium text-foreground">
        {conversationText.unreadDivider}
      </span>
      <span className="h-px flex-1 bg-primary/40" />
    </div>
  );
}

export type TimelineProps = {
  rows: readonly TimelineRow[];
  avatars?: boolean;
  readOnly?: boolean;
  highlightID?: string;
  highlightExcerpt?: string;
  locatedID?: string;
  selectMode?: boolean;
  selectedIDs?: ReadonlySet<string>;
  onToggleSelect?: (messageID: string, shiftKey: boolean, orderedSelectableIDs: string[]) => void;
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
  renderExtra?: (message: Message) => ReactNode;
  memberTitles?: ReadonlyMap<string, string>;
  contactHandles?: ReadonlyMap<string, string>;
  groupID?: string;
};

/**
 * Timeline renders pre-built TimelineRows with day/unread dividers kept inside each [data-mid]
 * wrapper so useChatViewport maintains scroll anchoring across page loads and album merges.
 */
export const Timeline = memo(function Timeline({
  rows,
  avatars,
  readOnly,
  highlightID,
  highlightExcerpt,
  locatedID,
  selectMode,
  selectedIDs,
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
  renderExtra,
  memberTitles,
  contactHandles,
  groupID,
}: TimelineProps) {
  const orderedSelectableIDsRef = useRef<string[]>([]);
  orderedSelectableIDsRef.current = rows
    .filter((r) => r.kind !== "notice")
    .map((r) => r.primary.id);

  const handleRowToggleSelect = useCallback(
    (id: string, shift: boolean) => {
      onToggleSelect?.(id, shift, orderedSelectableIDsRef.current);
    },
    [onToggleSelect],
  );

  return (
    <>
      {rows.map((row) => {
        const msgIDs = row.messages.map((m) => m.id);
        const isHighlighted = Boolean(highlightID && msgIDs.includes(highlightID));
        const isLocated = Boolean(locatedID && msgIDs.includes(locatedID));
        const isSelected = Boolean(selectedIDs && msgIDs.some((id) => selectedIDs.has(id)));
        const senderID = row.primary.senderID;

        return (
          <div
            key={row.key}
            data-mid={row.primary.id}
            data-mids={msgIDs.length > 1 ? msgIDs.join(",") : undefined}
            data-located={isLocated ? "true" : undefined}
            aria-label={isLocated ? chatText.locatingMessage : undefined}
          >
            {row.showDayDivider && <DayDivider time={row.primary.time} />}
            {row.showUnreadDivider && <UnreadDivider />}
            <MessageRow
              message={row.primary}
              albumMessages={row.kind === "album" ? row.messages : undefined}
              albumMedia={row.kind === "album" ? row.albumMedia : undefined}
              replyMessage={row.kind === "album" ? replyTargetOfRow(row) : row.primary}
              compact={row.compact}
              timeFormat="clock"
              avatars={avatars}
              readOnly={readOnly}
              highlighted={isHighlighted}
              highlightExcerpt={isHighlighted ? highlightExcerpt : undefined}
              selectMode={selectMode}
              selected={isSelected}
              onToggleSelect={onToggleSelect ? handleRowToggleSelect : undefined}
              onEnterSelectMode={onEnterSelectMode}
              onReply={onReply}
              onViewEvents={onViewEvents}
              onJumpToQuote={onJumpToQuote}
              onJumpToMessage={onJumpToMessage}
              onFilterBySender={onFilterBySender}
              onViewInDirectory={onViewInDirectory}
              onSelectContact={onSelectContact}
              onMentionClick={onMentionClick}
              onOpenThread={onOpenThread}
              onOpenComments={onOpenComments}
              pluginActions={pluginActions}
              onInvokePluginAction={onInvokePluginAction}
              extra={renderExtra?.(row.primary)}
              memberTitle={senderID ? memberTitles?.get(senderID) : undefined}
              contactHandle={senderID ? contactHandles?.get(senderID) : undefined}
              groupID={groupID}
            />
          </div>
        );
      })}
    </>
  );
});
