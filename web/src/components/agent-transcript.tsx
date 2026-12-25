import { useLocale } from "@/locales/runtime";
import { assistantText } from "@/locales/assistant";
import { chatText } from "@/locales/chat";
import type { Message, SubmessagePage } from "@/lib/api";
import { useQueries, useQueryClient, type InfiniteData } from "@tanstack/react-query";
import { originalCall, runCall, type CallBlock, type OriginalCall } from "@/lib/chat-workspace-history";
import type { ChatApprovalCardData } from "@/components/chat-approvals";
import type { ChatQuestionCard } from "@/components/chat-questions";
import { ProductCard } from "@/components/chat-workspace-result";
import { Button } from "@/components/ui/button";
import { memo, useEffect, useMemo } from "react";
import { PlainMessage, preloadMarkdown, turnBlockQuery, TurnView, UserBubble } from "@/components/assistant-turn";
import { turnPayloadOf, turnRefsOf, type Live, type Row } from "@/lib/turn";
import { cn } from "@/lib/utils";
import { MorningRefsBoundary } from "@/lib/workspace-refs";

export type AgentTranscriptProps = {
  channelID?: string;
  onResend?: (message: Message) => void;
  /** Ordered rows from buildRows: user input, reply segment, or a plain assistant message. */
  rows: readonly Row[];
  /** Live text of the reply segment still streaming, matched by message ID. */
  live?: Live;
  /** True while the local POST SSE stream is connected so collapsed running turns do not poll /submessages. */
  streamActive?: boolean;
  /** Unsaved input is hidden while a running reply is visible, so the bubble never appears below that reply. */
  pending?: Pick<Message, "content" | "media">;
  /** True while a request is in flight; shows a placeholder until a running row arrives. */
  busy?: boolean;
  /** True after the user clicked Stop for the active running turn. */
  stopping?: boolean;
  /** mid puts data-mid on each row so the chat scroller can anchor and locate rows. */
  mid?: boolean;
  /** locatedID highlights the row targeted by a chat deep link. */
  locatedID?: string;
  /** flush drops the components' own horizontal padding where the host already insets the list. */
  flush?: boolean;
  /** onToggleExpand notifies the viewport when a historical turn is expanded so sticky scroll yields. */
  onToggleExpand?: () => void;
  /** Session questions grouped by owning turn messageID for in-stream anchors and receipts. */
  questionsByMessageID?: ReadonlyMap<string, ChatQuestionCard[]>;
  /** Session approvals grouped by owning turn messageID for in-stream anchors and receipts. */
  approvalsByMessageID?: ReadonlyMap<string, ChatApprovalCardData[]>;
  /** True when the bottom Dock is currently collapsed to a single-line recovery bar. */
  dockCollapsed?: boolean;
  /** Re-expands a collapsed bottom Dock from an in-stream waiting anchor. */
  onExpandDock?: () => void;
};

/**
 * AgentTranscript renders an ordered agent conversation: the viewer's input, collapsed reply
 * segments whose ordered blocks load on demand, and assistant messages without a status. The
 * assistant page and the chat page's agent style share this component so there is one transcript.
 * Only the latest assistant row shows its copy control without hover or focus.
 */
export const AgentTranscript = memo(function AgentTranscript({ channelID, onResend, rows, live, streamActive = false, pending, busy, stopping = false, mid = false, locatedID, flush = false, onToggleExpand, questionsByMessageID, approvalsByMessageID, dockCollapsed = false, onExpandDock }: AgentTranscriptProps) {
  useLocale();
  useEffect(preloadMarkdown, []);
  const lastAssistantID = rows.findLast((row) => row.type !== "user")?.id;
  const hasTurnRow = rows.some((row) => row.type === "turn" && (row.message.status === "running" || row.id === live?.messageID));
  const showPending = !!pending && !hasTurnRow;
  const turns = channelID ? [] : rows.filter(row => row.type === "turn");
  const cache = useQueryClient();
  const observed = useQueries({ queries: turns.map(({ message }) => ({
    ...turnBlockQuery(channelID, message, cache), enabled: false,
    select: (data: InfiniteData<SubmessagePage>) => data.pages.flatMap(page => (page.items ?? []).flatMap(block => {
      if (block.type !== "tool") return [];
      const tool = block.data as CallBlock | undefined;
      const admitted = turnRefsOf(message.payload).runIDs;
      if (!tool || (!admitted.length && !["run.list", "run.start", "call"].includes(tool.name ?? ""))) return [];
      const call = originalCall(tool, block.status, admitted);
      return call?.runID ? [call] : [];
    })),
  })) });
  const runs = new Map<string, { at: string; call?: OriginalCall }>();
  for (const row of rows) {
    if (row.type === "message" && !row.message.channelID && row.message.senderID === "system") {
      for (const id of turnRefsOf(row.message.payload).runIDs) if (!runs.has(id)) runs.set(id, { at: row.id });
    }
  }
  turns.forEach((row, index) => {
    const meta = turnPayloadOf(row.message.payload);
    const admitted = turnRefsOf(row.message.payload).runIDs;
    const projectedCalls = meta.projectionVersion >= 2
      ? meta.callCards.flatMap((card) => {
        if (!admitted.length && !["run.list", "run.start", "call"].includes(card.name)) return [];
        const call = originalCall(card, card.status ?? row.message.status, admitted);
        return call?.runID ? [call] : [];
      })
      : (observed[index].data ?? []);
    for (const call of projectedCalls) {
      const result = runs.get(call.runID!);
      if (result) result.call ??= call;
      else runs.set(call.runID!, { at: row.id, call });
    }
  });
  const byMessage = new Map<string, OriginalCall[]>();
  for (const [id, { at, call }] of runs) {
    const cards = byMessage.get(at) ?? [];
    cards.push(call ?? runCall({ id }));
    byMessage.set(at, cards);
  }

  const visibleTexts = useMemo(() => {
    const out: (string | undefined)[] = [];
    for (const row of rows) {
      out.push(row.message.content);
      if (row.type === "turn") {
        for (const steer of row.steers) out.push(steer.content);
      }
    }
    if (pending?.content) out.push(pending.content);
    if (live?.text) out.push(live.text);
    return out;
  }, [rows, pending?.content, live?.text]);

  return (
    <MorningRefsBoundary texts={visibleTexts}>
      {rows.flatMap((row) => {
        const located = !!locatedID && row.id === locatedID;
        const message = (
          <div
            key={row.id}
            data-mid={mid ? row.id : undefined}
            data-located={located ? "true" : undefined}
            aria-label={located ? chatText.locatingMessage : undefined}
            className={cn(located && "my-2 rounded-lg border border-primary/50 bg-primary/5 px-2", flush && "[&>div]:px-0")}
          >
            {located && <p className="pt-2 text-xs font-medium">{chatText.locatingMessage}</p>}
            {row.type === "user" ? (
              <>
                <UserBubble message={row.message} />
                {row.message.status === "unconsumed" && onResend && <div className="flex justify-end px-4"><Button variant="ghost" size="sm" onClick={() => onResend(row.message)}>{chatText.editAndResend}</Button></div>}
              </>
            ) : row.type === "message" ? (
              <PlainMessage message={row.message} last={row.id === lastAssistantID} />
            ) : (
              <TurnView
                row={row}
                channelID={channelID}
                live={live?.messageID === row.id ? live : undefined}
                streamActive={streamActive}
                stopping={stopping}
                last={row.id === lastAssistantID}
                onToggleExpand={onToggleExpand}
                questions={questionsByMessageID?.get(row.id)}
                approvals={approvalsByMessageID?.get(row.id)}
                dockCollapsed={dockCollapsed}
                onExpandDock={onExpandDock}
              />
            )}
          </div>
        );
        const cards = (byMessage.get(row.id) ?? []).map(call => (
          <div key={`run:${call.runID}`} className={cn(!flush && "px-4")}><ProductCard call={call} sessionID={row.message.sessionID} /></div>
        ));
        return row.type === "message" ? [...cards, message] : [message, ...cards];
      })}

      {showPending && <div className={cn(flush && "[&>div]:px-0")}><UserBubble message={pending} pending /></div>}
      <p
        className={cn(!flush && "px-4", "text-xs text-muted-foreground", busy && !hasTurnRow ? "animate-pulse" : "sr-only")}
        role="status"
        aria-live="polite"
      >
        {busy && !hasTurnRow ? (stopping ? assistantText.stopping : chatText.working) : ""}
      </p>
    </MorningRefsBoundary>
  );
});
