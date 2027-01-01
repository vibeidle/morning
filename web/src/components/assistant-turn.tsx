import { useLocale } from "@/locales/runtime";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { useInfiniteQuery, useQuery, useQueryClient, type InfiniteData } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Check, ChevronRight, CircleAlert, Clock, Loader2, ScrollText, Square } from "lucide-react";
import { lazy, memo, Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { CopyButton, StatusBadge } from "@/components/common";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { EntityMentionChip } from "@/components/entity-mention-chip";
import { decodeLibraryMentionPath, parsePromptSegments } from "@/lib/prompt-mentions";
import { parseRouterTarget, libraryLink } from "@/lib/library";
import { MediaView } from "@/components/conversation/media/media-view";
import { Button } from "@/components/ui/button";
import { Badge, LoadError } from "@/components/ui/display";
import { client, unwrap, type Bot, type Message, type Page, type Submessage, type SubmessagePage } from "@/lib/api";
import { useBots } from "@/lib/bots";
import { isActiveStatus as isActiveRunStatus, runDetailQuery, runKeys } from "@/lib/runs";
import { useEvents } from "@/lib/events";
import { refreshLive } from "@/lib/live-cache";
import { formatMCPBytes, mcpServersQuery } from "@/lib/mcp";
import { CursorTracker } from "@/lib/query";
import {
  blockDuration,
  conciseToolError,
  countUnknownOutcomes,
  formatClock,
  runningElapsed,
  tokenText,
  turnHeadline,
  turnHeadlineParts,
  turnPayloadOf,
  turnRefsOf,
  type Live,
  type Row,
} from "@/lib/turn";
import { cn, formatDateTime, parseTime } from "@/lib/utils";
import { MorningRefsBoundary } from "@/lib/library-refs";
import { ApprovalReceipt, isApprovalActive, type ChatApprovalCardData } from "@/components/chat-approvals";
import { isQuestionActive, QuestionReceipt, type ChatQuestionCard } from "@/components/chat-questions";
import { ProductCard } from "@/components/chat-library-result";
import { isProductCardCall, originalCall, type CallBlock } from "@/lib/chat-library-history";
import { shared } from "@/locales/shared";

const loadMarkdown = () => import("./markdown");
const Markdown = lazy(loadMarkdown);
/** preloadMarkdown starts fetching the renderer before streamed text arrives. */
export const preloadMarkdown = () => void loadMarkdown();

/** Answer matches Markdown's line height without changing how the raw fallback wraps long tokens. */
function Answer({ text }: { text: string }) {
  const texts = useMemo(() => [text], [text]);
  return (
    <div data-locale-data className="prose max-w-(--doc-width) text-sm">
      <MorningRefsBoundary texts={texts}>
        <Suspense fallback={<div className="leading-[1.65] whitespace-pre-wrap">{text}</div>}>
          <Markdown text={text} className="prose-morning" resolveLibraryPaths />
        </Suspense>
      </MorningRefsBoundary>
    </div>
  );
}

function renderUserContent(
  content: string,
  segments: ReturnType<typeof parsePromptSegments> | null,
  botsByID?: Map<string, Bot>,
): ReactNode {
  if (!segments || !segments.some((seg) => seg.type === "mention")) return content;
  return segments.map((seg, index) => {
    if (seg.type === "text") return seg.text;
    if (seg.attrs.kind === "contact" || seg.attrs.kind === "group") {
      return (
        <EntityMentionChip
          key={`${seg.attrs.uri}:${index}`}
          kind="identity"
          id={seg.attrs.uri}
          name={seg.attrs.label}
          itemKind={seg.attrs.kind}
          follow
          className="mx-0.5 align-middle"
        />
      );
    }
    if (seg.attrs.kind === "bot") {
      const href = libraryLink(seg.attrs.uri);
      const target = href ? parseRouterTarget(href) : null;
      const matchedBot = seg.attrs.sourceID ? botsByID?.get(seg.attrs.sourceID) : undefined;
      const pillClass =
        "mx-0.5 inline-flex items-center gap-1 rounded-full border border-border/80 bg-background/80 px-1.5 py-0.5 align-middle text-xs font-medium leading-4 text-foreground transition-colors hover:bg-accent";
      if (target) {
        return (
          <Link
            key={`${seg.attrs.uri}:${index}`}
            to={target.to}
            search={target.search}
            hash={target.hash}
            data-mention-bot={seg.attrs.sourceID}
            className={pillClass}
          >
            <BotAvatar
              id={matchedBot?.id || seg.attrs.sourceID}
              avatar={matchedBot?.avatar}
              name={seg.attrs.label}
              disabled={matchedBot ? !matchedBot.enabled : false}
              size="xs"
            />
            <span className="max-w-[160px] truncate">{seg.attrs.label}</span>
          </Link>
        );
      }
      return (
        <span key={`${seg.attrs.uri}:${index}`} data-mention-bot={seg.attrs.sourceID} className={pillClass}>
          <BotAvatar
            id={matchedBot?.id || seg.attrs.sourceID}
            avatar={matchedBot?.avatar}
            name={seg.attrs.label}
            disabled={matchedBot ? !matchedBot.enabled : false}
            size="xs"
          />
          <span className="max-w-[160px] truncate">{seg.attrs.label}</span>
        </span>
      );
    }
    const libraryPath = decodeLibraryMentionPath(seg.attrs.uri) ?? seg.attrs.uri;
    return (
      <EntityMentionChip
        key={`${seg.attrs.uri}:${index}`}
        kind="file"
        id={libraryPath}
        path={libraryPath}
        name={seg.attrs.label}
        itemKind={seg.attrs.kind}
        follow
        className="mx-0.5 align-middle"
      />
    );
  });
}

/** UserBubble is the viewer's input on the right; pending marks an optimistic, unsaved message. */
export function UserBubble({ message, pending = false, label }: { message: Pick<Message, "content" | "media"> & Partial<Pick<Message, "status" | "time">>; pending?: boolean; label?: string }) {
  const segments = useMemo(
    () => (message.content?.includes("@[") ? parsePromptSegments(message.content) : null),
    [message.content],
  );
  const hasBotMentions = useMemo(
    () => Boolean(segments?.some((seg) => seg.type === "mention" && seg.attrs.kind === "bot")),
    [segments],
  );
  const botsQuery = useBots(hasBotMentions);
  const botsByID = useMemo(
    () => (botsQuery.data ? new Map(botsQuery.data.map((bot) => [bot.id, bot])) : undefined),
    [botsQuery.data],
  );
  const time = formatDateTime(message.time).split(" ")[1];
  return (
    <div className="group flex flex-col items-end gap-1 px-4">
      {label && <span className="text-xs text-faint">{label}</span>}
      {message.content && (
        <div
          data-locale-data
          className={cn(
            "max-w-[78%] rounded-[14px] bg-muted px-3.5 py-2 text-sm leading-[1.65] text-foreground whitespace-pre-wrap wrap-anywhere",
            pending && "opacity-70",
          )}
        >
          {renderUserContent(message.content, segments, botsByID)}
        </div>
      )}
      {message.media?.map((media, index) => <MediaView key={`${media.url}:${index}`} media={media} />)}
      {pending && <span className="text-xs text-muted-foreground" role="status">{assistantText.sending}</span>}
      {message.status === "unconsumed" && <span className="text-xs text-muted-foreground" role="status">{assistantText.notProcessed}</span>}
      {!pending && message.content && (
        <div className="flex items-center gap-1 opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100">
          {time && <span className="text-[11px] text-faint tabular">{time}</span>}
          <CopyButton value={message.content} label={shared.copy} className="size-6 text-faint hover:text-foreground" />
        </div>
      )}
    </div>
  );
}

/** runPollMs is the badge's fallback refresh; a run.finished event stops it immediately. */
const runPollMs = 5000;

/**
 * RunBadge shows a run's live status. It reads the same query key as the run page, so both share
 * one cache entry and one poll. A missing run only loses the status, never the link.
 */
function RunBadge({ runID }: { runID: string }) {
  const run = useQuery({
    ...runDetailQuery(runID),
    refetchInterval: (q) => (isActiveRunStatus(q.state.data?.status) ? runPollMs : false),
    retry: false,
  });
  const status = run.data?.status;
  return (
    <div className="min-w-0"><Link to="/runs/$runID" params={{ runID }}>
      <StatusBadge status={status} className="hover:underline">{formatMessage(assistantText.linkedRun, { id: runID.slice(-6) })}</StatusBadge>
    </Link></div>
  );
}

/** RunRefresher invalidates finished runs once per message instead of once per badge. */
function RunRefresher() {
  const queryClient = useQueryClient();
  useEvents(
    (event) => {
      if (event.type !== "run.finished") return;
      const runID = (event.data as { runID?: unknown } | undefined)?.runID;
      if (typeof runID === "string" && runID) refreshLive(queryClient, { queryKey: runKeys.detail(runID) });
    },
    () => refreshLive(queryClient, { queryKey: runKeys.detailPrefix() }),
  );
  return null;
}

function RefLinks({ payload }: { payload: unknown }) {
  const refs = turnRefsOf(payload);
  if (!refs.taskIDs.length && !refs.runIDs.length) return null;
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs">
      {!!refs.runIDs.length && <RunRefresher />}
      {refs.taskIDs.map((id) => (
        <Link key={id} to="/automations/$automationID" params={{ automationID: id }}>
          <Badge tone="primary" className="hover:underline">{assistantText.automation} {id.slice(-6)}</Badge>
        </Link>
      ))}
      {refs.runIDs.map((id) => (
        <RunBadge key={id} runID={id} />
      ))}
    </div>
  );
}

/** Controls is the icon row under an assistant message; only the latest reply keeps it persistently visible. */
function Controls({ text, time, last }: { text: string; time?: string; last: boolean }) {
  if (!text) return null;
  const clock = formatDateTime(time).split(" ")[1];
  return (
    <div
      className={cn(
        "-ml-1 flex w-fit items-center gap-1 transition-opacity",
        !last && "opacity-0 group-hover:opacity-100 focus-within:opacity-100",
      )}
    >
      <CopyButton value={text} label={assistantText.copyReply} className="size-6 text-faint hover:text-foreground" />
      {clock && <span className="text-[11px] text-faint tabular">{clock}</span>}
    </div>
  );
}

/** PlainMessage renders an assistant message without a status, such as a background Task delivery. */
export const PlainMessage = memo(function PlainMessage({ message, last = false }: { message: Message; last?: boolean }) {
  useLocale();
  const wake = !message.channelID && message.senderID === "system";
  const time = formatDateTime(message.time).split(" ")[1];
  return (
    <div className="group space-y-2 px-4">
      {wake ? <details className="text-xs text-muted-foreground">
        <summary className="w-fit cursor-pointer">{[shared.wakeEvent, time].filter(Boolean).join(" · ")}</summary>
        <p data-locale-data className="mt-1 whitespace-pre-wrap wrap-anywhere">{message.content}</p>
      </details> : message.content && <Answer text={message.content} />}
      <SubsessionNav channelID={message.channelID} sessionID={message.sessionID} subsessions={message.subsessions} />
      {!wake && <RefLinks payload={message.payload} />}
      {!wake && <Controls text={message.content ?? ""} time={message.time} last={last} />}
    </div>
  );
});

type SubsessionSummary = NonNullable<Message["subsessions"]>[number];

/** ThreadPanel loads one child thread; nested subsessions can be expanded one level at a time. */
function ThreadPanel({ channelID, sessionID, summary, onClose }: { channelID?: string; sessionID: string; summary: SubsessionSummary; onClose: () => void }) {
  const messages = useQuery({
    queryKey: ["subsession-messages", channelID, sessionID, summary.id],
    queryFn: () =>
      unwrap<Page<Message>>(
        channelID ? client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages", { params: { path: { channelID, sessionID }, query: { subsessionID: summary.id, limit: 500 } } }) : client.GET("/api/v1/chat/sessions/{sessionID}/messages", { params: { path: { sessionID }, query: { subsessionID: summary.id, limit: 500 } } }),
      ),
  });
  const items = messages.data?.items ?? [];
  return (
    <div className="mt-1 space-y-2 rounded-md border bg-muted/20 p-2">
      <div className="flex items-center justify-between gap-2 text-xs">
        <span className="min-w-0 truncate font-medium">{summary.name || summary.id}</span>
        <span className="shrink-0 text-muted-foreground">{summary.replyCount} {assistantText.replies}</span>
        <button type="button" onClick={onClose} className="shrink-0 text-muted-foreground hover:text-foreground">
          {assistantText.collapse}
        </button>
      </div>
      {messages.isPending && (
        <p className="text-xs text-muted-foreground" role="status">
          {assistantText.loadingThread}
        </p>
      )}
      {messages.error && <LoadError resource="messages" error={messages.error} onRetry={() => messages.refetch()} />}
      {!messages.isPending && !messages.error && !items.length && <p className="text-xs text-muted-foreground">{assistantText.noVisibleReplies}</p>}
      {items.map((item) => (
        <div key={item.id} className="space-y-1">
          <div data-locale-data className={cn("rounded-md px-2.5 py-2 text-sm whitespace-pre-wrap wrap-anywhere", item.isSelf ? "bg-muted" : "bg-background")}>{item.content}</div>
          <SubsessionNav channelID={channelID} sessionID={item.sessionID || sessionID} subsessions={item.subsessions} />
        </div>
      ))}
    </div>
  );
}

/** SubsessionNav lists direct child threads and opens one on demand. */
export function SubsessionNav({ channelID, sessionID, subsessions }: { channelID?: string; sessionID: string; subsessions?: Message["subsessions"] }) {
  const [selected, setSelected] = useState<string>();
  if (!subsessions?.length) return null;
  const active = subsessions.find((item) => item.id === selected);
  return (
    <div className="space-y-1">
      <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
        <span>{assistantText.subagentThreads}</span>
        {subsessions.map((item) => (
          <button
            key={item.id}
            type="button"
            aria-pressed={selected === item.id}
            onClick={() => setSelected(selected === item.id ? undefined : item.id)}
            className={cn(
              "rounded-md border px-2 py-0.5 hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
              selected === item.id && "bg-accent text-foreground",
            )}
          >
            <span className="max-w-48 truncate">{item.name || item.id}</span>
            <span className="ml-1 tabular opacity-70">{item.replyCount}</span>
          </button>
        ))}
      </div>
      {active && <ThreadPanel channelID={channelID} sessionID={sessionID} summary={active} onClose={() => setSelected(undefined)} />}
    </div>
  );
}

/** BlockData is the tool block's structured JSON; text, reasoning, compaction and notice leave it empty. */
type BlockData = CallBlock & {
  error?: string;
  kind?: unknown;
  title?: string;
  sessionID?: string;
};

function blockData(block: Submessage): BlockData {
  const raw = (block.data ?? {}) as Record<string, unknown>;
  const outcome = typeof raw.outcome === "string" && raw.outcome !== "" ? raw.outcome : undefined;
  const truncatedBytes =
    typeof raw.truncatedBytes === "number" && Number.isFinite(raw.truncatedBytes) && raw.truncatedBytes > 0
      ? raw.truncatedBytes
      : undefined;
  return {
    ...(raw as BlockData),
    outcome,
    truncatedBytes,
  };
}

function resolvedToolName(data: BlockData): string {
  if (data.name === "call" && data.arguments && typeof data.arguments === "object" && !Array.isArray(data.arguments)) {
    const wrapped = (data.arguments as Record<string, unknown>).name;
    if (typeof wrapped === "string" && wrapped !== "") return wrapped;
  }
  return data.name ?? "";
}

function mcpServerSlugOf(name: string): string | undefined {
  if (!name.startsWith("mcp.")) return undefined;
  const rest = name.slice(4);
  const dot = rest.indexOf(".");
  if (dot <= 0 || dot === rest.length - 1) return undefined;
  return rest.slice(0, dot);
}

function lookupMCPServerName(data: unknown, slug?: string): string | undefined {
  if (!slug || !data) return undefined;
  const items = Array.isArray(data)
    ? data
    : typeof data === "object" && Array.isArray((data as { items?: unknown }).items)
      ? (data as { items: unknown[] }).items
      : undefined;
  if (!items) return undefined;
  for (const item of items) {
    if (!item || typeof item !== "object") continue;
    const entry = item as { slug?: unknown; name?: unknown };
    if (entry.slug === slug && typeof entry.name === "string" && entry.name.trim() !== "") {
      return entry.name;
    }
  }
  return undefined;
}

function blockKey(block: Submessage): string {
  return block.id ?? `${block.type}-${block.position}`;
}

export function turnBlockQuery(channelID: string | undefined, message: Message, cache: ReturnType<typeof useQueryClient>) {
  const messageKey = ["submessages", channelID, message.sessionID, message.id];
  const runningBlocks = () => message.status === "running" ? undefined : cache.getQueryData<InfiniteData<SubmessagePage, string | undefined>>([...messageKey, "running"]);
  return { queryKey: [...messageKey, message.status ?? ""], initialData: runningBlocks };
}

function blockTitle(block: Submessage): string {
  const data = blockData(block);
  return data.title || data.name || assistantText.tools;
}

function isActiveStatus(status?: string): boolean {
  return status === "pending" || status === "running";
}

function isFailureStatus(status?: string): boolean {
  return status === "failed" || status === "canceled" || status === "interrupted";
}

function argumentText(value: unknown): string {
  if (value === undefined || value === null) return "";
  if (typeof value === "string") return value;
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

function OutputBlock({
  label,
  text,
  failed,
  truncated,
  mcpTruncatedBytes,
}: {
  label: string;
  text: string;
  failed?: boolean;
  truncated?: boolean;
  mcpTruncatedBytes?: number;
}) {
  const hasMCPTruncation = Boolean(mcpTruncatedBytes && mcpTruncatedBytes > 0);
  const shownBytes = hasMCPTruncation ? new TextEncoder().encode(text).length : 0;
  const totalBytes = hasMCPTruncation ? shownBytes + mcpTruncatedBytes! : 0;
  const truncationNote = hasMCPTruncation
    ? formatMessage(assistantText.mcpTruncatedHeadTailNote, {
        total: formatMCPBytes(totalBytes),
        omitted: formatMCPBytes(mcpTruncatedBytes!),
      })
    : assistantText.truncatedOnlyTheBeginningIsKept;
  return (
    <div className="space-y-1">
      <div className="text-[11px] text-muted-foreground">{label}</div>
      <pre className={cn("max-h-64 overflow-auto rounded-md border bg-muted/50 p-2 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all", failed && "text-destructive")}>{text || assistantText.empty}</pre>
      {(truncated || hasMCPTruncation) && <p className="text-[11px] text-muted-foreground">{truncationNote}</p>}
    </div>
  );
}

/** TimelineToolItem renders one flat tool step on the 1px vertical timeline (no 3rd-level nesting). */
function TimelineToolItem({
  block,
  turnSucceeded,
  mcpServersData,
}: {
  block: Submessage;
  turnSucceeded: boolean;
  mcpServersData?: unknown;
}) {
  const [open, setOpen] = useState(false);
  const data = blockData(block);
  const active = isActiveStatus(block.status);
  const failed = isFailureStatus(block.status);
  const unknownOutcome = data.outcome === "unknown";
  const toolName = resolvedToolName(data);
  const isMcpTool = toolName.startsWith("mcp.");
  const mcpServerName = lookupMCPServerName(mcpServersData, mcpServerSlugOf(toolName));
  const truncatedBytes = data.truncatedBytes;
  const hasHeadTailTruncation = Boolean(truncatedBytes && truncatedBytes > 0);
  const mcpTruncatedBytes = hasHeadTailTruncation ? truncatedBytes : undefined;
  const omittedSize = hasHeadTailTruncation ? formatMCPBytes(truncatedBytes!) : "";
  const title = blockTitle(block);
  const attemptLabel = /^[A-Za-z0-9]/.test(title) && !assistantText.attemptedPrefix.includes(" ") ? ` ${title}` : title;
  const displayTitle = failed && turnSucceeded && !unknownOutcome ? formatMessage(assistantText.attemptedPrefix, { label: attemptLabel }) : title;
  const collapsedError = failed && !unknownOutcome && data.error ? conciseToolError(data.error) : "";
  const state = active
    ? assistantText.running
    : unknownOutcome
      ? assistantText.mcpOutcomeUnknown
      : failed
        ? assistantText.failed
        : assistantText.done;
  const input = argumentText(data.arguments);
  const duration = blockDuration(block);
  const showOutput = data.output !== undefined || (isMcpTool && !active && !failed && !unknownOutcome && !data.error);
  const hasDetail = Boolean(input || data.error || showOutput || active);
  const dotClass = unknownOutcome
    ? "bg-background border-[1.5px] border-warning"
    : failed
      ? turnSucceeded
        ? "bg-background border-[1.5px] border-warning"
        : "bg-background border-[1.5px] border-destructive"
      : active
        ? "bg-foreground animate-pulse"
        : "bg-faint";

  return (
    <li className="relative text-[13px] leading-5">
      <span
        aria-hidden
        className={cn(
          "absolute -left-[16.5px] top-[6.5px] size-[7px] rounded-full shadow-[0_0_0_3px_var(--background)]",
          dotClass,
        )}
      />
      <button
        type="button"
        aria-expanded={hasDetail ? open : undefined}
        aria-label={formatMessage(assistantText.toolDisclosure, { value1: title, state })}
        disabled={!hasDetail}
        onClick={() => hasDetail && setOpen((v) => !v)}
        className="flex w-full min-w-0 items-center gap-1.5 rounded-control py-0.5 text-left text-[13px] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default"
      >
        <span className={cn("min-w-0 truncate", active && "animate-pulse text-foreground")}>{displayTitle}</span>
        {mcpServerName && (
          <span data-mcp-server-name="" className="max-w-40 shrink-0 truncate text-xs text-faint">
            {mcpServerName}
          </span>
        )}
        {unknownOutcome && (
          <Badge tone="warning" className="shrink-0 py-0 text-[11px]">
            {assistantText.mcpOutcomeUnknown}
          </Badge>
        )}
        {hasHeadTailTruncation && (
          <Badge tone="neutral" className="shrink-0 py-0 text-[11px]">
            {formatMessage(assistantText.mcpOmittedBytes, { size: omittedSize })}
          </Badge>
        )}
        {failed && !turnSucceeded && !unknownOutcome && <span className="shrink-0 text-xs text-destructive">{assistantText.failed}</span>}
        {hasDetail && (
          <ChevronRight className={cn("size-3 shrink-0 text-faint transition-transform", open && "rotate-90")} aria-hidden />
        )}
        {duration && (
          <span data-step-duration="" className="ml-auto shrink-0 pl-2 text-xs text-faint tabular-nums">
            {duration}
          </span>
        )}
      </button>
      {unknownOutcome && (
        <p
          role="status"
          className="mt-1 rounded-control border border-warning/30 bg-warning-soft px-2.5 py-1.5 text-xs leading-relaxed text-warning"
        >
          {assistantText.mcpOutcomeUnknownNote}
        </p>
      )}
      {failed && collapsedError && !open && (
        <p className={cn("mt-0.5 line-clamp-2 text-xs leading-[18px] wrap-anywhere", turnSucceeded ? "text-faint" : "text-destructive/90")}>
          {collapsedError}
        </p>
      )}
      {open && (
        <div className="mt-1.5 mb-1 space-y-2">
          {input && <OutputBlock label={assistantText.input} text={input} truncated={data.argumentsTruncated || block.truncated} />}
          {data.error ? (
            <OutputBlock
              label={assistantText.error}
              text={data.error}
              failed={!turnSucceeded && !unknownOutcome}
              mcpTruncatedBytes={mcpTruncatedBytes}
            />
          ) : showOutput ? (
            <OutputBlock
              label={assistantText.output}
              text={data.output ?? ""}
              failed={failed && !turnSucceeded && !unknownOutcome}
              truncated={Boolean(data.outputTruncated || block.truncated || hasHeadTailTruncation)}
              mcpTruncatedBytes={mcpTruncatedBytes}
            />
          ) : active ? (
            <p className="text-[11px] text-muted-foreground">{assistantText.waitingForTheResult}</p>
          ) : null}
        </div>
      )}
    </li>
  );
}

/** TimelineReasoningItem renders one flat reasoning step on the 1px vertical timeline. */
function TimelineReasoningItem({ block, running }: { block: Submessage; running: boolean }) {
  const [open, setOpen] = useState(false);
  if (!block.content) {
    if (running || isActiveStatus(block.status)) return null;
    return (
      <li className="relative text-[13px] leading-5 text-faint">
        <span
          aria-hidden
          className="absolute -left-[16.5px] top-[6.5px] size-[7px] rounded-full border-[1.5px] border-faint bg-background shadow-[0_0_0_3px_var(--background)]"
        />
        <span>{assistantText.thinkingNotReadable}</span>
      </li>
    );
  }
  const preview = block.content.trim().split(/\r?\n/, 1)[0] ?? "";
  const duration = blockDuration(block);
  return (
    <li className="relative text-[13px] leading-5">
      <span
        aria-hidden
        className="absolute -left-[16.5px] top-[6.5px] size-[7px] rounded-full border-[1.5px] border-faint bg-background shadow-[0_0_0_3px_var(--background)]"
      />
      <button
        type="button"
        aria-expanded={open}
        aria-label={assistantText.thinkingProcess}
        onClick={() => setOpen((v) => !v)}
        className="flex w-full min-w-0 items-center gap-1.5 rounded-control py-0.5 text-left text-[13px] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
      >
        <span className="min-w-0 truncate">
          {assistantText.thinking}
          {preview ? `：${preview}` : ""}
        </span>
        <ChevronRight className={cn("size-3 shrink-0 text-faint transition-transform", open && "rotate-90")} aria-hidden />
        {duration && (
          <span data-step-duration="" className="ml-auto shrink-0 pl-2 text-xs text-faint tabular-nums">
            {duration}
          </span>
        )}
      </button>
      {open && (
        <div className="mt-1 mb-1 max-h-64 overflow-auto text-xs leading-relaxed whitespace-pre-wrap text-muted-foreground">
          {block.content}
        </div>
      )}
    </li>
  );
}

function TimelineCompactionItem({ block }: { block: Submessage }) {
  const [open, setOpen] = useState(false);
  return (
    <li className="relative text-[13px] leading-5">
      <span
        aria-hidden
        className="absolute -left-[16.5px] top-[6.5px] size-[7px] rounded-full bg-faint shadow-[0_0_0_3px_var(--background)]"
      />
      <button
        type="button"
        aria-expanded={open}
        aria-label={assistantText.contextCompacted}
        onClick={() => setOpen((v) => !v)}
        className="flex w-full min-w-0 items-center gap-1.5 rounded-control py-0.5 text-left text-[13px] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
      >
        <ScrollText className="size-3.5 shrink-0" aria-hidden />
        <span>{assistantText.contextCompacted}</span>
        <ChevronRight className={cn("size-3 shrink-0 text-faint transition-transform", open && "rotate-90")} aria-hidden />
      </button>
      {open && (
        <div className="mt-1 mb-1 max-h-64 overflow-auto text-xs leading-relaxed whitespace-pre-wrap text-muted-foreground">
          {block.content ?? ""}
        </div>
      )}
    </li>
  );
}

/** LiveThinkingViewport keeps streaming reasoning pinned to the latest lines with a top fade when overflowing. */
function LiveThinkingViewport({ text }: { text: string }) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  const stickRef = useRef(true);
  const [fadeTop, setFadeTop] = useState(false);

  useLayoutEffect(() => {
    const el = scrollerRef.current;
    if (!el) return;
    if (stickRef.current) {
      el.scrollTop = el.scrollHeight;
    }
    setFadeTop(el.scrollHeight > el.clientHeight && el.scrollTop > 2);
  }, [text]);

  return (
    <div className="relative">
      <div
        ref={scrollerRef}
        data-live-thinking=""
        onScroll={() => {
          const el = scrollerRef.current;
          if (!el) return;
          stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight <= 8;
          setFadeTop(el.scrollHeight > el.clientHeight && el.scrollTop > 2);
        }}
        className="max-h-24 overflow-y-auto border-l border-border pl-3.5 text-[13px] leading-[1.7] whitespace-pre-wrap text-muted-foreground"
      >
        {text}
        <span
          aria-hidden="true"
          data-live-thinking-caret=""
          className="ml-0.5 inline-block h-[13px] w-[1.5px] translate-y-[2px] animate-pulse bg-muted-foreground"
        />
      </div>
      {fadeTop && (
        <div
          aria-hidden="true"
          data-live-thinking-fade=""
          className="pointer-events-none absolute inset-x-0 top-0 h-5 bg-gradient-to-b from-background to-transparent"
        />
      )}
    </div>
  );
}

/** useNow ticks once per second while active, for running timers. */
function useNow(active: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [active]);
  return now;
}

const failureLabels = {
  get failed() { return assistantText.processingFailed; },
  get interrupted() { return assistantText.interrupted; },
} as const;

const CHANNEL_STALE_RUNNING_MS = 15 * 60 * 1000;
const CHANNEL_STALE_RECHECK_MS = 30 * 1000;

/**
 * TurnView renders one reply segment:
 * - Running: single-line status anchor `Working m:ss` + pulsing active tool + expandable live Thinking
 *   (uses `before=END` tail polling only when no live SSE stream is attached).
 * - Settled: single quiet line with gray Check + ordered tool summary + non-shrinking healed/failed tail;
 *   zero `/submessages` requests before expansion.
 * - Expanded: flat 1px vertical timeline (no 3rd-level nesting); notifies viewport via `onToggleExpand`.
 * - Output: clean `ProductCard` below the answer for real writes (never embedded call audit or execution details).
 */
export const TurnView = memo(function TurnView({
  row,
  live,
  streamActive = false,
  stopping = false,
  channelID,
  last = false,
  onToggleExpand,
  questions,
  approvals,
  dockCollapsed = false,
  onExpandDock,
}: {
  row: Extract<Row, { type: "turn" }>;
  live?: Live;
  streamActive?: boolean;
  stopping?: boolean;
  channelID?: string;
  last?: boolean;
  onToggleExpand?: () => void;
  questions?: readonly ChatQuestionCard[];
  approvals?: readonly ChatApprovalCardData[];
  dockCollapsed?: boolean;
  onExpandDock?: () => void;
}) {
  useLocale();
  const { message, turn, steers } = row;
  const status = message.status ?? "";
  const running = status === "running";
  const [openState, setOpenState] = useState<{ open: boolean; running: boolean }>({ open: false, running });
  const open = openState.running === running ? openState.open : false;
  const [liveThinkOpen, setLiveThinkOpen] = useState(true);
  const now = useNow(running);
  const pageTracker = useRef(new CursorTracker("after"));
  const lastStaleCheckRef = useRef(0);
  const cache = useQueryClient();
  const payloadMeta = turnPayloadOf(message.payload);
  const hasProjectionV2 = payloadMeta.projectionVersion >= 2;

  const details = useInfiniteQuery({
    ...turnBlockQuery(channelID, message, cache),
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) => {
      const page = await unwrap<SubmessagePage>(
        channelID
          ? client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/submessages", {
              params: { path: { channelID, sessionID: message.sessionID, messageID: message.id }, query: { after: pageParam, limit: 100 } },
            })
          : client.GET("/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages", {
              params: { path: { sessionID: message.sessionID, messageID: message.id }, query: { after: pageParam, limit: 100 } },
            }),
      );
      if (!pageParam) pageTracker.current.reset();
      return pageTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (lastPage) => (lastPage.pagination.has_more_after ? lastPage.pagination.after_cursor : undefined),
    enabled: open,
    staleTime: (query) => (running || !query.state.dataUpdateCount ? 0 : Infinity),
    refetchInterval: running && open && !streamActive ? 2000 : false,
  });

  const pollTail = running && !streamActive && !live && !channelID && (!open || details.hasNextPage);
  const liveTail = useQuery({
    queryKey: ["submessages-tail", message.sessionID, message.id],
    enabled: pollTail,
    refetchInterval: pollTail ? 2000 : false,
    queryFn: () =>
      unwrap<SubmessagePage>(
        client.GET("/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages", {
          params: { path: { sessionID: message.sessionID, messageID: message.id }, query: { before: "END", limit: 100 } },
        }),
      ),
  });

  const detailBlocks = details.data?.pages.flatMap((page) => page.items ?? []) ?? [];
  const turnStartedMs = parseTime(turn.startedAt)?.getTime();
  const turnEndMs = turnStartedMs !== undefined ? turnStartedMs + Math.max(0, turn.durationMs) : undefined;
  const messageTimeMs = parseTime(message.time)?.getTime();
  const lastActivityMs =
    turnEndMs !== undefined && messageTimeMs !== undefined
      ? Math.max(turnEndMs, messageTimeMs)
      : (turnEndMs ?? messageTimeMs);
  const detailsSettledInterrupted =
    open &&
    details.dataUpdatedAt > 0 &&
    detailBlocks.length > 0 &&
    detailBlocks.some((block) => block.status === "interrupted") &&
    !detailBlocks.some((block) => isActiveStatus(block.status));

  useEffect(() => {
    if (!running || !channelID) {
      lastStaleCheckRef.current = 0;
      return;
    }
    const staleAt = lastActivityMs !== undefined ? lastActivityMs + CHANNEL_STALE_RUNNING_MS : undefined;
    const pastStale = staleAt !== undefined && now > staleAt;
    if (!pastStale && !detailsSettledInterrupted) {
      lastStaleCheckRef.current = 0;
      return;
    }
    if (lastStaleCheckRef.current > 0 && now - lastStaleCheckRef.current < CHANNEL_STALE_RECHECK_MS) {
      return;
    }
    const filters = [
      { queryKey: ["messages", channelID, message.sessionID] as const },
      ...(message.subsessionID
        ? [{ queryKey: ["subsession-messages", channelID, message.sessionID, message.subsessionID] as const }]
        : []),
    ];
    const matching = filters.flatMap((filter) => cache.getQueryCache().findAll(filter));
    if (matching.length === 0) return;
    if (pastStale && !detailsSettledInterrupted && staleAt !== undefined) {
      const latestFetch = matching.reduce((max, query) => Math.max(max, query.state.dataUpdatedAt), 0);
      if (latestFetch > staleAt && now - latestFetch < CHANNEL_STALE_RECHECK_MS) {
        return;
      }
    }
    lastStaleCheckRef.current = now;
    for (const filter of filters) {
      refreshLive(cache, filter);
    }
  }, [running, channelID, lastActivityMs, now, detailsSettledInterrupted, cache, message.sessionID, message.subsessionID]);

  const tailBlocks = liveTail.data?.items ?? [];
  const mergedBlocks = useMemo(() => {
    if (!running || !open) return detailBlocks;
    const hasTail = pollTail && tailBlocks.length > 0;
    const hasLive = Boolean(live && live.blocks.length > 0);
    if (!hasTail && !hasLive) return detailBlocks;
    const indexByID = new Map<string, number>();
    const ordered: Submessage[] = [];
    const upsertBlock = (block: Submessage, fromLive = false) => {
      const key = blockKey(block);
      const existingIdx = indexByID.get(key);
      if (existingIdx !== undefined) {
        const existing = ordered[existingIdx];
        if (fromLive && existing.type === "tool" && block.type === "tool") {
          const existingData = (existing.data ?? {}) as Record<string, unknown>;
          const incomingData = (block.data ?? {}) as Record<string, unknown>;
          const mergedData = Object.keys(incomingData).length > 0 ? { ...existingData, ...incomingData } : existing.data;
          ordered[existingIdx] = {
            ...existing,
            status: existing.status === "running" && block.status ? block.status : existing.status,
            content: existing.content || block.content,
            data: mergedData as Submessage["data"],
          };
          return;
        }
        if (fromLive && existing.content && block.content && existing.content.length > block.content.length) {
          ordered[existingIdx] = { ...block, content: existing.content };
        } else {
          ordered[existingIdx] = block;
        }
      } else {
        indexByID.set(key, ordered.length);
        ordered.push(block);
      }
    };
    for (const block of detailBlocks) upsertBlock(block);
    if (hasTail) {
      for (const block of tailBlocks) upsertBlock(block);
    }
    if (hasLive && live) {
      for (const lb of live.blocks) {
        if (lb.type !== "text" && lb.type !== "reasoning" && lb.type !== "tool") continue;
        upsertBlock(
          {
            id: lb.id,
            position: ordered.length,
            type: lb.type,
            status: lb.status ?? "running",
            content: lb.text,
            data: (lb.data ??
              (lb.tool
                ? { name: lb.tool.name, title: lb.tool.title, kind: lb.tool.kind }
                : undefined)) as Submessage["data"],
          },
          true,
        );
      }
    }
    return ordered;
  }, [detailBlocks, tailBlocks, running, open, pollTail, live]);
  const visible = mergedBlocks.filter((block) => !(block.type === "text" && !block.content));

  const hasMCPServerTool = useMemo(
    () =>
      open &&
      visible.some(
        (block) => block.type === "tool" && mcpServerSlugOf(resolvedToolName(blockData(block))) !== undefined,
      ),
    [open, visible],
  );
  const mcpServersQueryRes = useQuery({
    ...mcpServersQuery(),
    enabled: hasMCPServerTool,
    staleTime: 60_000,
    retry: false,
  });

  const liveReasoningText = useMemo(() => {
    if (live?.reasoning) return live.reasoning;
    if (!running || channelID) return "";
    const fromTail = tailBlocks
      .filter((b) => b.type === "reasoning" && b.content)
      .map((b) => b.content!)
      .join("\n\n");
    return fromTail;
  }, [live?.reasoning, running, channelID, tailBlocks]);

  const liveAnswerText = useMemo(() => {
    if (live?.text) return live.text;
    if (!running || channelID) return "";
    return tailBlocks
      .filter((b) => b.type === "text" && b.status === "running" && b.content)
      .map((b) => b.content!)
      .join("\n\n");
  }, [live?.text, running, channelID, tailBlocks]);

  const activeToolLabel = useMemo(() => {
    if (live?.activeTool) return live.activeTool.title || live.activeTool.name;
    if (!running || channelID) return "";
    const active = tailBlocks.findLast((b) => b.type === "tool" && isActiveStatus(b.status));
    return active ? blockTitle(active) : "";
  }, [live?.activeTool, running, channelID, tailBlocks]);

  const answer = !running && message.content ? message.content : "";
  const showAnswer = !!answer && (!open || !visible.some((block) => block.type === "text"));
  const failure = status === "failed" || status === "interrupted" ? status : undefined;
  const canceled = status === "canceled";
  const activeApproval = !channelID ? approvals?.find(isApprovalActive) : undefined;
  const activeQuestion = !channelID ? questions?.find(isQuestionActive) : undefined;
  const unifiedWaitingKind =
    !running && status === "awaiting_input" && (activeApproval || activeQuestion)
      ? activeApproval
        ? activeApproval.status === "dispatching"
          ? "approval_dispatching"
          : activeApproval.status === "pending"
            ? "approval_pending"
            : "paused"
        : activeQuestion!.status === "pending"
          ? "question_pending"
          : "paused"
      : undefined;
  const waitingLabel =
    unifiedWaitingKind === "approval_dispatching"
      ? assistantText.approvalDispatchingShort
      : unifiedWaitingKind === "approval_pending"
        ? assistantText.waitingForApproval
        : unifiedWaitingKind === "question_pending"
          ? assistantText.waitingForYourAnswer
          : unifiedWaitingKind === "paused"
            ? assistantText.paused
            : undefined;
  const unknownCount = countUnknownOutcomes(payloadMeta.callCards, visible);
  const headlineParts = turnHeadlineParts(turn, status, payloadMeta.toolSummary, waitingLabel, unknownCount);
  const headline = turnHeadline(turn, status, payloadMeta.toolSummary, unknownCount);
  const admitted = turnRefsOf(message.payload).runIDs;
  const visibleQuestions = useMemo(
    () =>
      (questions ?? []).filter(
        (q) => !(unifiedWaitingKind === "question_pending" && q.id === activeQuestion?.id && q.status === "pending"),
      ),
    [questions, unifiedWaitingKind, activeQuestion?.id],
  );
  const visibleApprovals = useMemo(
    () =>
      (approvals ?? []).filter(
        (a) =>
          !(
            (unifiedWaitingKind === "approval_pending" || unifiedWaitingKind === "approval_dispatching") &&
            a.id === activeApproval?.id &&
            (a.status === "pending" || a.status === "dispatching")
          ),
      ),
    [approvals, unifiedWaitingKind, activeApproval?.id],
  );

  const collapsedNotices = hasProjectionV2
    ? payloadMeta.notices.map((text, index) => ({ key: `notice-${index}`, text }))
    : visible.filter((block) => block.type === "notice").map((block) => ({ key: blockKey(block), text: block.content ?? "" }));

  const productCards = useMemo(() => {
    if (channelID) return [];
    const source = hasProjectionV2
      ? payloadMeta.callCards.map((card) => ({
          key: card.blockID,
          call: originalCall(card, card.status ?? message.status, admitted),
        }))
      : visible
          .filter((block) => block.type === "tool")
          .map((block) => ({
            key: blockKey(block),
            call: originalCall({ ...blockData(block), step: block.step }, block.status, admitted),
          }));
    return source.flatMap(({ key, call }) => (call && !call.runID && (isProductCardCall(call) || Boolean(call.scriptID)) ? [{ key, call }] : []));
  }, [channelID, hasProjectionV2, payloadMeta.callCards, message.status, admitted, visible]);

  function handleToggle() {
    const next = !open;
    setOpenState({ open: next, running });
    if (next) onToggleExpand?.();
  }

  return (
    <div className="group space-y-2.5 px-4">
      {running ? (
        <div className="flex flex-col gap-1.5">
          <button
            type="button"
            aria-expanded={open}
            aria-label={
              stopping
                ? assistantText.stopping
                : formatMessage(assistantText.workingElapsed, { elapsed: formatClock(runningElapsed(turn, now)) })
            }
            onClick={handleToggle}
            className="-ml-2 inline-flex h-[26px] w-fit max-w-full items-center gap-2 rounded-[7px] px-2 text-left text-[13px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
          >
            <span aria-hidden className="size-1.5 shrink-0 animate-pulse rounded-full bg-foreground" />
            <span className="shrink-0 text-foreground" role="status" aria-live="polite">
              {stopping ? assistantText.stopping : assistantText.working}
            </span>
            <span className="shrink-0 text-faint tabular" aria-hidden>
              {formatClock(runningElapsed(turn, now))}
            </span>
            {activeToolLabel && !stopping && (
              <span className="min-w-0 animate-pulse truncate text-muted-foreground">
                · {activeToolLabel}
              </span>
            )}
            <ChevronRight className={cn("size-3.5 shrink-0 text-faint transition-transform", open && "rotate-90")} aria-hidden />
          </button>

          {!open && liveReasoningText && (
            <div className="flex flex-col gap-1.5">
              <button
                type="button"
                aria-expanded={liveThinkOpen}
                onClick={() => setLiveThinkOpen((v) => !v)}
                className="-ml-2 inline-flex h-6 w-fit items-center gap-1.5 rounded-[6px] px-2 text-[13px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
              >
                <span>{assistantText.thinking}</span>
                <ChevronRight className={cn("size-3 text-faint transition-transform", liveThinkOpen && "rotate-90")} aria-hidden />
              </button>
              {liveThinkOpen && <LiveThinkingViewport text={liveReasoningText} />}
            </div>
          )}
        </div>
      ) : unifiedWaitingKind ? (
        <div
          data-question-anchor={activeQuestion && unifiedWaitingKind === "question_pending" ? activeQuestion.id : undefined}
          data-approval-anchor={
            activeApproval && (unifiedWaitingKind === "approval_pending" || unifiedWaitingKind === "approval_dispatching")
              ? activeApproval.id
              : undefined
          }
          className="flex items-center gap-1"
        >
          <button
            type="button"
            aria-expanded={open}
            aria-label={formatMessage(assistantText.activityDisclosure, {
              headline: headlineParts.main,
              action: open ? assistantText.collapse : assistantText.expand,
            })}
            onClick={handleToggle}
            className="-ml-2 inline-flex h-[26px] min-w-0 items-center gap-2 rounded-[7px] px-2 text-left text-[13px] text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
          >
            {unifiedWaitingKind === "approval_dispatching" ? (
              <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" aria-hidden />
            ) : unifiedWaitingKind === "approval_pending" ? (
              <span aria-hidden className="size-2 shrink-0 animate-pulse rounded-full border-[1.5px] border-warning" />
            ) : unifiedWaitingKind === "question_pending" ? (
              <span aria-hidden className="size-2 shrink-0 animate-pulse rounded-full border-[1.5px] border-foreground" />
            ) : (
              <Clock className="size-3.5 shrink-0 text-faint" aria-hidden />
            )}
            <span className="min-w-0 truncate">{headlineParts.main}</span>
            <ChevronRight className={cn("size-3.5 shrink-0 text-faint transition-transform", open && "rotate-90")} aria-hidden />
          </button>
          {dockCollapsed && onExpandDock && (
            <button
              type="button"
              onClick={onExpandDock}
              className="h-[26px] shrink-0 rounded-control px-2 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
            >
              {assistantText.expand}
            </button>
          )}
        </div>
      ) : (
        <button
          type="button"
          aria-expanded={open}
          aria-label={formatMessage(assistantText.activityDisclosure, { headline, action: open ? assistantText.collapse : assistantText.expand })}
          onClick={handleToggle}
          className="-ml-2 inline-flex h-[26px] w-fit max-w-full items-center gap-1.5 rounded-[7px] px-2 text-left text-[13px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
        >
          {status === "succeeded" && (
            unknownCount > 0
              ? <CircleAlert className="size-3.5 shrink-0 text-warning" aria-hidden />
              : <Check className="size-3.5 shrink-0 text-faint" aria-hidden />
          )}
          {canceled && <Square className="size-3 shrink-0 text-faint" aria-hidden />}
          <span className="min-w-0 truncate tabular">{headlineParts.main}</span>
          {headlineParts.suffix && (
            <span
              className={cn(
                "shrink-0 whitespace-nowrap",
                headlineParts.suffixTone === "failed"
                  ? "text-destructive"
                  : headlineParts.suffixTone === "warning"
                    ? "text-warning"
                    : "text-faint",
              )}
            >
              · {headlineParts.suffix}
            </span>
          )}
          {Boolean(channelID) && turn.usage && turn.usage.total > 0 && (
            <span className="hidden shrink-0 tabular opacity-80 sm:inline">· {tokenText(turn.usage.total)} tokens</span>
          )}
          <ChevronRight className={cn("size-3.5 shrink-0 text-faint transition-transform", open && "rotate-90")} aria-hidden />
        </button>
      )}

      {open && (
        <div className="ml-1.5 border-l border-border pl-3">
          {details.isPending && <p className="text-xs text-muted-foreground" role="status">{assistantText.loadingActivity}</p>}
          {details.error && <LoadError resource="agentEntry" error={details.error} onRetry={() => (details.isFetchNextPageError ? details.fetchNextPage() : details.refetch())} />}
          {!details.isPending && !details.error && !visible.length && !details.hasNextPage && !details.isFetchingNextPage && (
            <p className="text-xs text-muted-foreground">{assistantText.noRecordedSteps}</p>
          )}
          {visible.length > 0 && (
            <ul className="m-0 list-none space-y-1.5 p-0">
              {visible.map((block) => {
                if (block.type === "tool") {
                  return (
                    <TimelineToolItem
                      key={blockKey(block)}
                      block={block}
                      turnSucceeded={status === "succeeded"}
                      mcpServersData={mcpServersQueryRes.data}
                    />
                  );
                }
                if (block.type === "reasoning") {
                  return <TimelineReasoningItem key={blockKey(block)} block={block} running={running} />;
                }
                if (block.type === "compaction") {
                  return <TimelineCompactionItem key={blockKey(block)} block={block} />;
                }
                if (block.type === "text") {
                  return (
                    <li key={blockKey(block)} className="pt-1">
                      <Answer text={block.content ?? ""} />
                    </li>
                  );
                }
                return (
                  <li key={blockKey(block)} className="text-xs whitespace-pre-wrap wrap-anywhere text-muted-foreground">
                    {block.content ?? ""}
                  </li>
                );
              })}
            </ul>
          )}
          {!details.error && (details.hasNextPage || details.isFetchingNextPage) && (
            <div className="mt-2 flex items-center gap-2 text-xs text-muted-foreground">
              <span>{assistantText.moreStepsNotLoaded}</span>
              <Button variant="ghost" size="sm" disabled={details.isFetchingNextPage} onClick={() => void details.fetchNextPage()}>
                {details.isFetchingNextPage ? assistantText.loading : assistantText.loadMore}
              </Button>
            </div>
          )}
        </div>
      )}

      {!open && !channelID && collapsedNotices.map((notice) => (
        <p key={notice.key} className="text-xs whitespace-pre-wrap wrap-anywhere text-muted-foreground">{notice.text}</p>
      ))}

      {steers.map((steer) => (
        <UserBubble key={steer.id} message={steer} label={channelID ? assistantText.addInstruction : assistantText.steer} />
      ))}

      {!channelID && visibleQuestions.length > 0 && (
        <div className="space-y-1.5">
          {visibleQuestions.map((q) => (
            <QuestionReceipt
              key={q.id}
              card={q}
              dockCollapsed={dockCollapsed}
              onExpandDock={onExpandDock}
            />
          ))}
        </div>
      )}

      {!channelID && visibleApprovals.length > 0 && (
        <div className="space-y-1.5">
          {visibleApprovals.map((a) => (
            <ApprovalReceipt
              key={a.id}
              card={a}
              dockCollapsed={dockCollapsed}
              onExpandDock={onExpandDock}
            />
          ))}
        </div>
      )}

      {running && !open && liveAnswerText && <Answer text={liveAnswerText} />}

      {canceled && turn.error && (
        <div className="flex items-center gap-2 text-[13px] text-muted-foreground" role="status">
          <Square className="size-3 shrink-0 text-faint" aria-hidden />
          <span className="wrap-anywhere">{turn.error}</span>
        </div>
      )}

      {failure && (
        <div className="flex items-start gap-1.5 rounded-md border border-destructive/25 bg-destructive/5 px-3 py-2 text-sm text-destructive" role="status">
          <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span className="wrap-anywhere">
            {failureLabels[failure]}
            {turn.error && `：${turn.error}`}
          </span>
        </div>
      )}

      {showAnswer && <Answer text={answer} />}

      {productCards.map(({ key, call }) => (
        <ProductCard key={key} call={call} sessionID={message.sessionID} />
      ))}

      <SubsessionNav channelID={channelID} sessionID={message.sessionID} subsessions={message.subsessions} />
      <RefLinks payload={message.payload} />
      <Controls text={answer} time={message.time} last={last} />
    </div>
  );
});
