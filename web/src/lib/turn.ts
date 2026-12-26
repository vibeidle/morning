import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import type { ChatStreamEvent, Message } from "./api";
import type { CallBlock } from "./chat-workspace-history";
import { compareTime, formatSpan, parseTime } from "./utils";

/**
 * View model for Agent reply segments (payload.turn and submessages).
 *
 * A reply segment is an assistant message with a non-empty status. payload.turn carries
 * only the collapsed summary; ordered content blocks come from the submessage.list endpoint.
 * Everything here is a pure function over those shapes.
 */

export const toolKinds = ["read", "search", "edit", "command", "web", "other"] as const;
export type ToolKind = (typeof toolKinds)[number];
export type RunStatus = "running" | "succeeded" | "failed" | "canceled" | "interrupted";
export type TurnUsage = { input: number; output: number; cacheRead: number; cacheWrite: number; reasoning: number; total: number };
export type TurnStats = { steps: number; texts: number; reasoning: number; tools: number; failedTools: number; kinds: Partial<Record<ToolKind, number>> };
export type TurnToolSummaryItem = { kind: ToolKind; name: string; count: number; failed: number };
export type TurnToolSummary = { items: TurnToolSummaryItem[]; totalTools: number; failedTools: number };
export type Turn = {
  startedAt?: string;
  durationMs: number;
  model?: string;
  error?: string;
  usage?: TurnUsage;
  stats?: TurnStats;
  changedFileCount: number;
};
/** TurnRefs are the built-in Channel's payload links next to payload.turn. */
export type TurnRefs = { taskIDs: string[]; runIDs: string[] };
/** ProjectedCall is a lightweight tool summary embedded in BuiltinMessageData (projectionVersion >= 2). */
export type ProjectedCall = CallBlock & { blockID: string; name: string; status?: string };
/** TurnPayloadMeta carries inline projection metadata so collapsed turns need zero /submessages requests. */
export type TurnPayloadMeta = {
  projectionVersion: number;
  notices: string[];
  callCards: ProjectedCall[];
  toolSummary?: TurnToolSummary;
};

function object(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}
function str(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}
function num(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}
function strings(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((v): v is string => typeof v === "string" && v !== "") : [];
}
function kindOf(value: unknown): ToolKind {
  return (toolKinds as readonly unknown[]).includes(value) ? (value as ToolKind) : "other";
}

/** turnOf reads payload.turn; undefined means the message has no turn summary. */
export function turnOf(payload: unknown): Turn | undefined {
  const raw = object(object(payload)?.turn);
  if (!raw) return undefined;
  const usage = object(raw.usage);
  const stats = object(raw.stats);
  const kinds = object(stats?.kinds);
  return {
    startedAt: str(raw.startedAt),
    durationMs: num(raw.durationMs),
    model: str(raw.model),
    error: str(raw.error),
    usage: usage && { input: num(usage.input), output: num(usage.output), cacheRead: num(usage.cacheRead), cacheWrite: num(usage.cacheWrite), reasoning: num(usage.reasoning), total: num(usage.total) },
    stats: stats && {
      steps: num(stats.steps),
      texts: num(stats.texts),
      reasoning: num(stats.reasoning),
      tools: num(stats.tools),
      failedTools: num(stats.failedTools),
      kinds: Object.fromEntries(toolKinds.flatMap((k) => (num(kinds?.[k]) > 0 ? [[k, num(kinds?.[k])]] : []))),
    },
    changedFileCount: num(raw.changedFileCount),
  };
}

export function turnRefsOf(payload: unknown): TurnRefs {
  const raw = object(payload);
  return { taskIDs: strings(raw?.taskIDs), runIDs: strings(raw?.runIDs) };
}

export function turnToolSummaryOf(payload: unknown): TurnToolSummary | undefined {
  const raw = object(object(payload)?.toolSummary);
  if (!raw) return undefined;
  const items: TurnToolSummaryItem[] = [];
  if (Array.isArray(raw.items)) {
    for (const entry of raw.items) {
      const obj = object(entry);
      const count = num(obj?.count);
      if (!obj || count <= 0) continue;
      items.push({
        kind: kindOf(obj.kind),
        name: str(obj.name) ?? "",
        count,
        failed: num(obj.failed),
      });
    }
  }
  const totalTools = num(raw.totalTools) || items.reduce((sum, item) => sum + item.count, 0);
  const failedTools = num(raw.failedTools) || items.reduce((sum, item) => sum + item.failed, 0);
  return { items, totalTools, failedTools };
}

export function turnPayloadOf(payload: unknown): TurnPayloadMeta {
  const raw = object(payload);
  const projectionVersion = num(raw?.projectionVersion);
  const notices = strings(raw?.notices);
  const callCards: ProjectedCall[] = [];
  if (Array.isArray(raw?.callCards)) {
    for (const item of raw.callCards) {
      const card = object(item);
      const name = str(card?.name);
      if (!card || !name) continue;
      const truncatedBytes = num(card.truncatedBytes);
      callCards.push({
        blockID: str(card.blockID) ?? name,
        step: str(card.step),
        callID: str(card.callID),
        name,
        status: str(card.status),
        arguments: card.arguments,
        argumentsTruncated: card.argumentsTruncated === true,
        output: typeof card.output === "string" ? card.output : undefined,
        outputTruncated: card.outputTruncated === true,
        outcome: str(card.outcome),
        truncatedBytes: truncatedBytes > 0 ? truncatedBytes : undefined,
        scriptReceiptID: str(card.scriptReceiptID),
        targets: Array.isArray(card.targets) ? (card.targets as CallBlock["targets"]) : undefined,
      });
    }
  }
  return { projectionVersion, notices, callCards, toolSummary: turnToolSummaryOf(payload) };
}

// Conversation rows

export type Row =
  | { type: "user"; id: string; message: Message }
  | { type: "turn"; id: string; message: Message; turn: Turn; steers: Message[] }
  /** An assistant message without a status, e.g. a background Run delivery. */
  | { type: "message"; id: string; message: Message };

/** isReplySegment identifies a reply segment by its status column. */
function isReplySegment(message: Message): boolean {
  return message.isSelf === false && !!message.status && !(!message.channelID && message.senderID === "system");
}

/**
 * isSteer identifies ordinary user input that can belong to the preceding reply segment:
 * it is not itself the replyTo target of a segment (that would be the segment's trigger).
 */
function isSteer(message: Message, owners: ReadonlySet<string>): boolean {
  return !!message.isSelf && !message.status && !!message.id && !owners.has(message.id);
}

/**
 * acceptsSteers reports whether a reply segment is still open. The payload contract makes `time`
 * the segment's start (unchanged on update) and `durationMs` the elapsed time when written, so no
 * timestamp marks the end of a running segment; `status` is the only run state (see pkg/channel/model/message.go).
 */
function acceptsSteers(segment: Message): boolean {
  return segment.status === "running";
}

/** subMillis reads the microsecond digits Date drops, e.g. "…00.123456Z" gives 456. */
function subMillis(time?: string): number {
  const fraction = time?.match(/\.(\d+)/)?.[1] ?? "";
  return Number(fraction.slice(3, 6).padEnd(3, "0"));
}

/**
 * compareMessages orders by instant with microsecond precision (the built-in Channel places a
 * reply segment 1µs after its trigger), then puts user input before assistant output, then by ID.
 */
function compareMessages(a: Message, b: Message): number {
  return (
    compareTime(a.time, b.time) ||
    subMillis(a.time) - subMillis(b.time) ||
    Number(b.isSelf) - Number(a.isSelf) ||
    (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)
  );
}

/**
 * buildRows orders messages by time and groups each reply segment as one row. User messages
 * that are the replyTo target of a segment are its trigger and stay standalone; other user
 * messages after a running segment are steers of that segment row, while input reported after
 * the segment finished stays its own row behind it.
 */
export function buildRows(messages: readonly Message[]): Row[] {
  const sorted = [...messages].sort(compareMessages);
  const triggers = new Set(sorted.filter(isReplySegment).flatMap((m) => (m.replyTo ? [m.replyTo] : [])));
  const rows: Row[] = [];
  for (const message of sorted) {
    if (isReplySegment(message)) {
      const turn = turnOf(message.payload) ?? { durationMs: 0, changedFileCount: 0 };
      rows.push({ type: "turn", id: message.id, message, turn, steers: [] });
      continue;
    }
    if (isSteer(message, triggers)) {
      const owner = rows.findLast((r): r is Extract<Row, { type: "turn" }> => r.type === "turn");
      if (owner && acceptsSteers(owner.message)) {
        owner.steers.push(message);
        continue;
      }
    }
    rows.push({ type: message.isSelf ? "user" : "message", id: message.id, message });
  }
  return rows;
}

// Live streaming model

export type LiveTool = {
  id: string;
  name: string;
  title?: string;
  kind: ToolKind;
  status: string;
};

export type LiveBlock = {
  id: string;
  type: string;
  text: string;
  status?: string;
  tool?: LiveTool;
  data?: Record<string, unknown>;
};

/** Live is the in-flight state of one reply segment separating text, reasoning, and active tool. */
export type Live = {
  messageID: string;
  text: string;
  reasoning: string;
  activeTool?: LiveTool;
  blocks: LiveBlock[];
};

function joinBlocks(blocks: LiveBlock[], targetType: "text" | "reasoning"): string {
  return blocks
    .filter((block) => block.type === targetType && block.text !== "")
    .map((block) => block.text)
    .join("\n\n");
}

function activeToolOf(blocks: LiveBlock[]): LiveTool | undefined {
  for (let i = blocks.length - 1; i >= 0; i--) {
    const block = blocks[i];
    if (block.type === "tool" && block.tool && (block.status === "running" || block.status === "pending")) {
      return block.tool;
    }
  }
  return undefined;
}

function finalizeLive(messageID: string, blocks: LiveBlock[]): Live {
  return {
    messageID,
    blocks,
    text: joinBlocks(blocks, "text"),
    reasoning: joinBlocks(blocks, "reasoning"),
    activeTool: activeToolOf(blocks),
  };
}

/**
 * applyFrame folds submessage and submessage.delta frames into typed blocks:
 * - Complete `submessage` snapshots replace existing blocks by ID.
 * - `submessage.delta` respects `blockType` ("text" | "reasoning").
 * - Untyped deltas for unknown block IDs are staged as "pending" (never mixed into answer text)
 *   until a typed delta or complete `submessage` arrives and resolves the block's real type.
 */
export function applyFrame(live: Live | undefined, event: ChatStreamEvent): Live | undefined {
  if (event.type !== "submessage" && event.type !== "submessage.delta") return live;
  const messageID = event.messageID ?? "";
  const current: Live = live && live.messageID === messageID ? live : { messageID, text: "", reasoning: "", blocks: [] };
  if (event.type === "submessage") {
    const submessage = event.submessage;
    if (!submessage?.id) return current;
    const text = submessage.content ?? "";
    const type = submessage.type ?? "text";
    const status = submessage.status;
    let tool: LiveTool | undefined;
    if (type === "tool") {
      const data = object(submessage.data);
      tool = {
        id: submessage.id,
        name: str(data?.name) ?? "",
        title: str(data?.title),
        kind: kindOf(data?.kind),
        status: status ?? "",
      };
    }
    const nextBlock: LiveBlock = { id: submessage.id, type, text, status, tool, data: object(submessage.data) };
    const blocks = current.blocks.some((block) => block.id === submessage.id)
      ? current.blocks.map((block) => (block.id === submessage.id ? nextBlock : block))
      : [...current.blocks, nextBlock];
    return finalizeLive(messageID, blocks);
  }
  const id = event.submessageID;
  if (!id || !event.delta) return current;
  const incomingType = event.blockType === "text" || event.blockType === "reasoning" ? event.blockType : undefined;
  const exists = current.blocks.some((block) => block.id === id);
  const blocks = exists
    ? current.blocks.map((block) => {
        if (block.id !== id) return block;
        const resolvedType = block.type === "pending" && incomingType ? incomingType : block.type;
        return { ...block, type: resolvedType, text: block.text + event.delta };
      })
    : [...current.blocks, { id, type: incomingType ?? "pending", text: event.delta }];
  return finalizeLive(messageID, blocks);
}

// Wording

const kindPhrases: Record<ToolKind, (n: number) => string> = {
  read: (n) => formatMessage(assistantText.readCount, { count: n }),
  search: (n) => formatMessage(assistantText.searchCount, { count: n }),
  edit: (n) => formatMessage(assistantText.editCount, { count: n }),
  command: (n) => formatMessage(assistantText.commandCount, { count: n }),
  web: (n) => formatMessage(assistantText.webCount, { count: n }),
  other: (n) => formatMessage(assistantText.otherToolCount, { count: n }),
};

export type SummaryBucket =
  | "search_chats"
  | "read_tables"
  | "update_tables"
  | "update_table_schema"
  | "read_docs"
  | "write_docs"
  | "check_outbox"
  | "draft_messages"
  | "request_outbound"
  | "check_automations"
  | "automations"
  | "bots"
  | "analysis"
  | "scripts"
  | "runs"
  | "mcp"
  | ToolKind;

export function summaryBucketOf(item: TurnToolSummaryItem): SummaryBucket {
  const name = item.name.toLowerCase();
  if (name.startsWith("mcp.")) return "mcp";
  if (name === "channel.history" || name === "channel.search" || name === "channel.sessions" || name === "message.search" || name === "messages.search" || name === "message.list" || name === "messages.list" || name === "cache.history" || name.startsWith("channel.read") || name.startsWith("channel.list")) {
    return "search_chats";
  }
  if (name === "outbox.list" || name === "outbox.get" || name === "outbox.read") return "check_outbox";
  if (name === "outbox.draft") return "draft_messages";
  if (name === "outbox.send" || name === "channel.send") return "request_outbound";
  if (name === "table.read" || name === "table.query" || name === "table.schema" || name === "table.aggregate" || name === "table.outputschema" || name === "table.list") {
    return "read_tables";
  }
  if (name === "table.create" || name === "table.column" || name === "table.view") return "update_table_schema";
  if (name === "table.upsert" || name === "table.batch" || name === "table.delete") return "update_tables";
  if (name === "doc.read" || name === "doc.search" || name === "doc.list") return "read_docs";
  if (name === "doc.write" || name === "doc.edit" || name === "doc.manage") return "write_docs";
  if (name === "automation.list" || name === "automation.get" || name === "automation.read") return "check_automations";
  if (name.startsWith("automation.")) return "automations";
  if (name === "bot.save" || name === "bot.update" || name === "bot.create" || name === "bot.delete") return "bots";
  if (name.startsWith("analyze.")) return "analysis";
  if (name === "execute") return "scripts";
  if (name === "run.start" || name === "run.list") return "runs";
  return item.kind;
}

function formatSummaryBucket(bucket: SummaryBucket, count: number): string {
  const one = count === 1;
  switch (bucket) {
    case "search_chats":
      return one ? assistantText.summarySearchChatsOne : formatMessage(assistantText.summarySearchChats, { count });
    case "read_tables":
      return one ? assistantText.summaryReadTablesOne : formatMessage(assistantText.summaryReadTables, { count });
    case "update_tables":
      return one ? assistantText.summaryUpdateTablesOne : formatMessage(assistantText.summaryUpdateTables, { count });
    case "update_table_schema":
      return one ? assistantText.summaryUpdateTableSchemaOne : formatMessage(assistantText.summaryUpdateTableSchema, { count });
    case "read_docs":
      return one ? assistantText.summaryReadDocsOne : formatMessage(assistantText.summaryReadDocs, { count });
    case "write_docs":
      return one ? assistantText.summaryWriteDocsOne : formatMessage(assistantText.summaryWriteDocs, { count });
    case "check_outbox":
      return one ? assistantText.summaryCheckOutboxOne : formatMessage(assistantText.summaryCheckOutbox, { count });
    case "draft_messages":
      return one ? assistantText.summaryDraftMessagesOne : formatMessage(assistantText.summaryDraftMessages, { count });
    case "request_outbound":
      return one ? assistantText.summaryRequestOutboundOne : formatMessage(assistantText.summaryRequestOutbound, { count });
    case "check_automations":
      return one ? assistantText.summaryCheckAutomationsOne : formatMessage(assistantText.summaryCheckAutomations, { count });
    case "automations":
      return one ? assistantText.summaryAutomationsOne : formatMessage(assistantText.summaryAutomations, { count });
    case "bots":
      return one ? assistantText.summaryBotsOne : formatMessage(assistantText.summaryBots, { count });
    case "analysis":
      return one ? assistantText.summaryAnalysisOne : formatMessage(assistantText.summaryAnalysis, { count });
    case "scripts":
      return one ? assistantText.summaryScriptsOne : formatMessage(assistantText.summaryScripts, { count });
    case "runs":
      return one ? assistantText.summaryRunsOne : formatMessage(assistantText.summaryRuns, { count });
    case "mcp":
      return one ? assistantText.summaryMcpOne : formatMessage(assistantText.summaryMcp, { count });
    default:
      return kindPhrases[bucket](count);
  }
}

/**
 * toolSummarySentence renders an ordered natural-language aggregation from payload.toolSummary
 * preserving the first-appearance order of tool categories.
 */
export function toolSummarySentence(summary?: TurnToolSummary): string {
  if (!summary || !summary.items.length) return "";
  const order: SummaryBucket[] = [];
  const counts = new Map<SummaryBucket, number>();
  for (const item of summary.items) {
    if (item.count <= 0) continue;
    const bucket = summaryBucketOf(item);
    if (!counts.has(bucket)) order.push(bucket);
    counts.set(bucket, (counts.get(bucket) ?? 0) + item.count);
  }
  return order.map((bucket) => formatSummaryBucket(bucket, counts.get(bucket)!)).join(assistantText.listSeparator);
}

/**
 * kindsSentence renders tool counts, such as four reads and three commands. order lists kinds as they
 * first appeared; summaries without block order (payload.turn.stats) use the fixed kind order.
 */
export function kindsSentence(kinds: Partial<Record<ToolKind, number>>, running = false, order: readonly ToolKind[] = toolKinds): string {
  const text = order.flatMap((k) => ((kinds[k] ?? 0) > 0 ? [kindPhrases[k](kinds[k]!)] : [])).join(assistantText.separator);
  return text && running ? formatMessage(assistantText.runningActivity, { text }) : text;
}

export function toolKindOf(value: unknown): ToolKind {
  return kindOf(value);
}

/** formatClock renders a running timer as m:ss. */
export function formatClock(ms: number): string {
  const seconds = Math.max(0, Math.floor(ms / 1000));
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
}

/** runningElapsed continues the stored running duration on the client clock. */
export function runningElapsed(turn: Turn, now: number): number {
  const started = parseTime(turn.startedAt)?.getTime();
  return Math.max(turn.durationMs, started === undefined ? 0 : now - started);
}

const verbs: Record<Exclude<RunStatus, "running">, string> = {
  get succeeded() { return assistantText.processed; },
  get failed() { return assistantText.processingFailed; },
  get canceled() { return assistantText.stopped; },
  get interrupted() { return assistantText.interrupted; },
};

export type TurnHeadlineParts = {
  main: string;
  suffix?: string;
  suffixTone?: "healed" | "failed" | "warning";
};

/** countUnknownOutcomes counts unique tool calls with outcome === "unknown" across projected callCards and loaded blocks. */
export function countUnknownOutcomes(
  callCards?: readonly ProjectedCall[],
  blocks?: readonly { id?: string; position?: number; type?: string; data?: unknown }[],
): number {
  const seen = new Set<string>();
  let fallbackIndex = 0;
  for (const card of callCards ?? []) {
    if (card.outcome === "unknown") {
      seen.add(card.blockID || `card-${fallbackIndex++}`);
    }
  }
  for (const block of blocks ?? []) {
    if (block.type !== "tool") continue;
    const data = object(block.data);
    if (data?.outcome === "unknown") {
      seen.add(block.id || (block.position !== undefined ? `tool-${block.position}` : `block-${fallbackIndex++}`));
    }
  }
  return seen.size;
}

/** formatBinaryBytes formats byte counts with binary units (B / KiB / MiB). */
export function formatBinaryBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const kib = bytes / 1024;
  if (kib < 1024) return `${kib < 10 ? Number(kib.toFixed(1)) : Math.round(kib)} KiB`;
  const mib = kib / 1024;
  return `${mib < 10 ? mib.toFixed(1) : Math.round(mib)} MiB`;
}

/**
 * turnHeadlineParts splits the collapsed summary line into the truncatable main summary
 * and the non-shrinking healed/failed/warning tail badge.
 */
export function turnHeadlineParts(
  turn: Turn,
  status: string,
  toolSummary?: TurnToolSummary,
  waitingLabel?: string,
  unknownCount = 0,
): TurnHeadlineParts {
  if (status === "awaiting_input") return { main: waitingLabel ?? assistantText.waitingForYourAnswer };
  if (status === "running") return { main: assistantText.working };
  if (!(status in verbs)) return { main: "" };
  const parts = [`${verbs[status as Exclude<RunStatus, "running">]} ${formatSpan(turn.durationMs)}`];
  let suffix: string | undefined;
  let suffixTone: "healed" | "failed" | "warning" | undefined;
  let rawFailedTools = 0;

  if (toolSummary && toolSummary.totalTools > 0) {
    const sentence = toolSummarySentence(toolSummary) || formatMessage(assistantText.toolCalls, { count: toolSummary.totalTools });
    parts.push(sentence);
    rawFailedTools = toolSummary.failedTools;
  } else if (!toolSummary && turn.stats && turn.stats.tools > 0) {
    const sentence = kindsSentence(turn.stats.kinds) || formatMessage(assistantText.toolCalls, { count: turn.stats.tools });
    parts.push(sentence);
    rawFailedTools = turn.stats.failedTools;
  }

  const nonUnknownFailed = Math.max(0, rawFailedTools - unknownCount);
  const suffixParts: string[] = [];
  if (unknownCount > 0) {
    suffixParts.push(
      unknownCount === 1
        ? assistantText.unknownOutcomeSuffixOne
        : formatMessage(assistantText.unknownOutcomeSuffix, { count: unknownCount }),
    );
  }
  if (nonUnknownFailed > 0) {
    if (status === "succeeded") {
      suffixParts.push(formatMessage(assistantText.healedSuffix, { count: nonUnknownFailed }));
    } else {
      suffixParts.push(formatMessage(assistantText.failedSuffix, { count: nonUnknownFailed }));
    }
  }
  if (suffixParts.length > 0) {
    suffix = suffixParts.join(" · ");
    suffixTone =
      unknownCount > 0
        ? nonUnknownFailed > 0 && status !== "succeeded"
          ? "failed"
          : "warning"
        : status === "succeeded"
          ? "healed"
          : "failed";
  }

  if (turn.changedFileCount > 0) parts.push(formatMessage(assistantText.changedFiles, { count: turn.changedFileCount }));
  return { main: parts.join(" · "), suffix, suffixTone };
}

/**
 * turnHeadline is the collapsed line of a finished reply segment, combining elapsed time
 * with ordered tool summary (or fallback tool-kind counts) and healed/failed/warning tail.
 */
export function turnHeadline(turn: Turn, status: string, toolSummary?: TurnToolSummary, unknownCount = 0): string {
  const { main, suffix } = turnHeadlineParts(turn, status, toolSummary, undefined, unknownCount);
  return suffix ? `${main} · ${suffix}` : main;
}

/** tokenText renders a token count compactly, e.g. "1.2k". */
export function tokenText(n: number): string {
  if (n < 1000) return String(n);
  if (n < 1_000_000) return `${(n / 1000).toFixed(n < 10_000 ? 1 : 0)}k`;
  return `${(n / 1_000_000).toFixed(1)}M`;
}

/** blockDuration formats a submessage block's real elapsed span when timing metadata is present. */
export function blockDuration(block: { data?: unknown }): string {
  const data = (block.data ?? {}) as { durationMs?: unknown; startedAt?: unknown; finishedAt?: unknown };
  if (typeof data.durationMs === "number" && Number.isFinite(data.durationMs) && data.durationMs > 0) {
    return formatSpan(data.durationMs);
  }
  const start = typeof data.startedAt === "string" ? parseTime(data.startedAt)?.getTime() : undefined;
  const end = typeof data.finishedAt === "string" ? parseTime(data.finishedAt)?.getTime() : undefined;
  if (start !== undefined && end !== undefined && end >= start) {
    return formatSpan(end - start);
  }
  return "";
}

const TOOL_ERROR_PREFIXES = [
  "Tool not executed because the turn ended:",
  "Tool failed:",
] as const;

const TOOL_ERROR_MODEL_SUFFIXES = [
  " The target is temporarily unavailable;",
  " Explain the required action to the user",
  " The tool was not executed and no side effects occurred;",
  " Check the arguments and available resources",
  " Do not infer that actions already taken were rolled back",
  " Error code:",
  " Reason:",
  " Hint:",
  " Expected input:",
] as const;

/**
 * conciseToolError strips model-facing retry/argument instructions from toolFailureText
 * so the collapsed timeline row shows only the concise failure outcome; full raw text stays in expanded detail and Side Peek.
 */
export function conciseToolError(raw: string): string {
  let text = raw.trim();
  for (const prefix of TOOL_ERROR_PREFIXES) {
    if (text.startsWith(prefix)) {
      text = text.slice(prefix.length).trim();
      break;
    }
  }
  let cut = text.length;
  for (const marker of TOOL_ERROR_MODEL_SUFFIXES) {
    const idx = text.indexOf(marker);
    if (idx > 0 && idx < cut) cut = idx;
  }
  text = text.slice(0, cut).trim();
  if (text.endsWith(".")) text = text.slice(0, -1).trim();
  return text || raw.trim();
}
