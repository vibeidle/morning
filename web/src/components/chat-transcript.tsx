import { useEffect, useMemo, useRef } from "react";
import { AgentTranscript } from "@/components/agent-transcript";
import { Timeline, type MessageMenuActionItem } from "@/components/conversation";
import type { Message } from "@/lib/api";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import type { Contact, Quote } from "@/lib/message-payload";
import { buildTimelineRows, type TimelineRow } from "@/lib/timeline";
import { buildRows, type Live } from "@/lib/turn";
import { MorningRefsBoundary } from "@/lib/workspace-refs";

export type TranscriptStyle = "agent" | "im";

/**
 * defaultTranscriptStyle picks the history rendering for a Channel type. Local coding agents
 * (claude-code, codex, opencode, pi, antigravity, and legacy morning-cli) read as input plus reply segments;
 * every other source keeps the IM message stream, including example-im.
 */
export function defaultTranscriptStyle(
  channelType?: string,
  builtinView?: "conversation" | "agent-turn",
): TranscriptStyle {
  if (builtinView === "agent-turn") return "agent";
  if (builtinView === "conversation") return "im";
  return isLocalAgentChannelType(channelType) || channelType === "morning-cli" ? "agent" : "im";
}

export type ChatTranscriptProps = {
  channelID: string;
  /** Channel.type from the API; the page passes it for the default style. */
  channelType?: string;
  /** Optional explicit builtinView from Channel uiManifest. */
  builtinView?: "conversation" | "agent-turn";
  items: Message[];
  timelineRows?: readonly TimelineRow[];
  groupID?: string;
  locating?: boolean;
  messageID?: string;
  highlightID?: string;
  highlightExcerpt?: string;
  unreadBeforeMessageID?: string;
  selectMode?: boolean;
  selectedIDs?: ReadonlySet<string>;
  onToggleSelect?: (messageID: string, shiftKey: boolean, orderedSelectableIDs: string[]) => void;
  onEnterSelectMode?: (message: Message) => void;
  live?: Live;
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
};

/**
 * ChatTranscript renders the chat page's history in the fixed style for the Channel type or builtinView.
 * Agent style keeps AgentTranscript untouched; IM style uses the v2 left-aligned Timeline with stable album keys.
 */
export function ChatTranscript({
  channelID,
  channelType,
  builtinView,
  items,
  timelineRows,
  groupID,
  locating = false,
  messageID,
  highlightID,
  highlightExcerpt,
  unreadBeforeMessageID,
  selectMode,
  selectedIDs,
  onToggleSelect,
  onEnterSelectMode,
  live,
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
}: ChatTranscriptProps) {
  const selected = defaultTranscriptStyle(channelType, builtinView);
  const agentRows = useMemo(() => (selected === "agent" ? buildRows(items) : []), [selected, items]);
  const visibleTexts = useMemo(() => (selected === "im" ? items.map((m) => m.content) : []), [selected, items]);
  const prevAlbumKeysRef = useRef<Map<string, string>>(new Map());

  const timelineResult = useMemo(() => {
    if (selected !== "im" || timelineRows) return undefined;
    return buildTimelineRows(items, {
      unreadBeforeMessageID,
      prevAlbumKeyByMessageID: prevAlbumKeysRef.current,
    });
  }, [selected, timelineRows, items, unreadBeforeMessageID]);

  useEffect(() => {
    if (timelineResult) {
      prevAlbumKeysRef.current = timelineResult.albumKeyByMessageID;
    }
  }, [timelineResult]);

  if (selected === "agent") {
    return (
      <AgentTranscript
        channelID={channelID}
        rows={agentRows}
        live={live}
        mid
        flush
        locatedID={locating ? messageID : undefined}
      />
    );
  }

  return (
    <MorningRefsBoundary texts={visibleTexts}>
      <Timeline
        rows={timelineRows ?? timelineResult?.rows ?? []}
        avatars
        groupID={groupID}
        highlightID={highlightID}
        highlightExcerpt={highlightExcerpt}
        locatedID={locating ? messageID : undefined}
        selectMode={selectMode}
        selectedIDs={selectedIDs}
        onToggleSelect={onToggleSelect}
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
      />
    </MorningRefsBoundary>
  );
}
