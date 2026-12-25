import { chatText } from "@/locales/chat";
import { getLocale } from "@/locales/locale-state";
import { useMemo } from "react";
import { AgentTranscript } from "@/components/agent-transcript";
import { MessageItem, shouldGroup, type MessageMenuActionItem } from "@/components/message";
import type { Message } from "@/lib/api";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import { buildRows, type Live } from "@/lib/turn";
import { cn, parseTime } from "@/lib/utils";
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

function dayKey(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  return `${dt.getFullYear()}-${String(dt.getMonth() + 1).padStart(2, "0")}-${String(dt.getDate()).padStart(2, "0")}`;
}

function formatDayDivider(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  const locale = getLocale() === "zh-Hans" ? "zh-CN" : "en-US";
  return dt.toLocaleDateString(locale, { year: "numeric", month: "short", day: "numeric", weekday: "short" });
}

export type ChatTranscriptProps = {
  channelID: string;
  /** Channel.type from the API; the page passes it for the default style. */
  channelType?: string;
  /** Optional explicit builtinView from Channel uiManifest. */
  builtinView?: "conversation" | "agent-turn";
  items: Message[];
  locating?: boolean;
  messageID?: string;
  live?: Live;
  onReply?: (message: Message) => void;
  onViewEvents?: (message: Message) => void;
  pluginActions?: readonly MessageMenuActionItem[];
  onInvokePluginAction?: (actionKey: string, message: Message) => void;
};

/**
 * ChatTranscript renders the chat page's history in the fixed style for the Channel type or builtinView.
 * Agent style groups reply segments through buildRows; IM style stays the existing avatar/bubble stream
 * with the same row anchors and location highlight, plus day dividers and optional hover Reply actions.
 */
export function ChatTranscript({ channelID, channelType, builtinView, items, locating = false, messageID, live, onReply, onViewEvents, pluginActions, onInvokePluginAction }: ChatTranscriptProps) {
  const selected = defaultTranscriptStyle(channelType, builtinView);
  const rows = useMemo(() => (selected === "agent" ? buildRows(items) : []), [selected, items]);
  const visibleTexts = useMemo(() => (selected === "im" ? items.map((m) => m.content) : []), [selected, items]);

  if (selected === "agent") {
    return <AgentTranscript channelID={channelID} rows={rows} live={live} mid flush locatedID={locating ? messageID : undefined} />;
  }

  return (
    <MorningRefsBoundary texts={visibleTexts}>
      {items.map((message, index) => {
        const located = locating && message.id === messageID;
        const currentDay = dayKey(message.time);
        const prevDay = index > 0 ? dayKey(items[index - 1]?.time) : "";
        const showDivider = Boolean(currentDay && currentDay !== prevDay && index > 0);
        return (
          <div
            key={message.id}
            data-mid={message.id}
            data-located={located ? "true" : undefined}
            className={cn(located && "my-2 rounded-lg border border-primary/50 bg-primary/5 px-2")}
            aria-label={located ? chatText.locatingMessage : undefined}
          >
            {showDivider && (
              <div className="my-4 flex items-center gap-3" role="separator">
                <span className="h-px flex-1 bg-border-subtle" />
                <span className="text-[11px] text-faint tabular whitespace-nowrap">{formatDayDivider(message.time)}</span>
                <span className="h-px flex-1 bg-border-subtle" />
              </div>
            )}
            {located && <p className="pt-2 text-xs font-medium">{chatText.locatingMessage}</p>}
            <MessageItem
              message={message}
              compact={!showDivider && shouldGroup(items[index - 1], message)}
              avatars
              onReply={onReply}
              onViewEvents={onViewEvents}
              pluginActions={pluginActions}
              onInvokePluginAction={onInvokePluginAction}
            />
          </div>
        );
      })}
    </MorningRefsBoundary>
  );
}
