import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  Layers,
  Loader2,
  ScrollText,
  Search,
  Sparkles,
  XCircle,
} from "lucide-react";
import { useMemo, useState } from "react";
import { CopyButton } from "@/components/common";
import { Code } from "@/components/ui/display";
import { isPlainObject, type TraceNode } from "@/lib/api";
import { isActiveStatus, useLiveNow } from "@/lib/runs";
import { cn, formatDuration, prettyJSON } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { runsText } from "@/locales/runs";
import { shared } from "@/locales/shared";

export function formatDurationMs(ms?: number): string {
  if (ms === undefined || !Number.isFinite(ms) || ms < 0) return "";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const seconds = ms / 1000;
  if (seconds < 60) return `${seconds.toFixed(1)}s`;
  const mins = Math.floor(seconds / 60);
  const rem = Math.round(seconds % 60);
  return `${mins}m ${rem}s`;
}

function nodeDuration(node: TraceNode, now?: number): string {
  if (isActiveStatus(node.status) && node.startedAt) {
    return formatDuration(node.startedAt, undefined, true, now);
  }
  return node.durationMs !== undefined
    ? formatDurationMs(node.durationMs)
    : formatDuration(node.startedAt, node.finishedAt, isActiveStatus(node.status), now);
}

function formatReceiptError(errVal: unknown): string {
  if (typeof errVal === "string" && errVal.trim()) return errVal.trim();
  if (!isPlainObject(errVal)) return "";
  const msg = typeof errVal.message === "string" ? errVal.message.trim() : "";
  const code = typeof errVal.code === "string" ? errVal.code.trim() : "";
  const fieldPath = typeof errVal.fieldPath === "string" ? errVal.fieldPath.trim() : "";
  const base = msg || code;
  if (!base) return "";
  return fieldPath ? `${base} (${fieldPath})` : base;
}

/** extractSoftReceiptError detects uncommitted/failed workspace write receipts wrapped inside succeeded tool entries. */
export function extractSoftReceiptError(node: TraceNode): string | undefined {
  const out = unwrapToolOutput(node.output);
  if (!isPlainObject(out)) return undefined;
  const isWriteReceipt =
    out.committed === false ||
    (out.status === "failed" &&
      (typeof out.requestID === "string" || typeof out.atomicity === "string") &&
      (isPlainObject(out.error) || Array.isArray(out.items)));
  if (!isWriteReceipt) return undefined;
  const topErr = formatReceiptError(out.error);
  if (topErr) return topErr;
  if (Array.isArray(out.items)) {
    for (const item of out.items) {
      if (isPlainObject(item) && item.status === "failed") {
        const itemErr = formatReceiptError(item.error);
        if (itemErr) return itemErr;
      }
    }
  }
  return runsText.writeReceiptFailed;
}

function isFailedNode(node: TraceNode): boolean {
  return node.status === "failed" || Boolean(node.error) || Boolean(extractSoftReceiptError(node));
}

function pathBasename(raw: string): string {
  const clean = raw.trim().replace(/\/+$/, "");
  if (!clean) return "";
  const idx = clean.lastIndexOf("/");
  const base = idx >= 0 ? clean.slice(idx + 1) : clean;
  return base.replace(/\.(md|data)$/i, "");
}

function truncateText(text: string, maxLen = 72): string {
  const clean = text.replace(/\s+/g, " ").trim();
  if (clean.length <= maxLen) return clean;
  return `${clean.slice(0, maxLen - 1)}…`;
}

/** unwrapToolArgs extracts tool arguments from either recordedTool {arguments} or plain object input. */
export function unwrapToolArgs(input: unknown): Record<string, unknown> {
  if (!isPlainObject(input)) return {};
  let args: Record<string, unknown> = input;
  if (isPlainObject(input.arguments)) {
    args = input.arguments;
  }
  if (typeof args.name === "string" && isPlainObject(args.args)) {
    args = args.args;
  }
  return args;
}

/** unwrapToolOutput extracts parsed JSON or readable text from []llm.Message or direct tool output. */
export function unwrapToolOutput(output: unknown): unknown {
  if (Array.isArray(output)) {
    for (let i = output.length - 1; i >= 0; i -= 1) {
      const msg = output[i];
      if (!isPlainObject(msg)) continue;
      const text = extractMessageText(msg);
      if (text) {
        try {
          return JSON.parse(text);
        } catch {
          return text;
        }
      }
    }
    return output;
  }
  if (typeof output === "string") {
    const trimmed = output.trim();
    if ((trimmed.startsWith("{") && trimmed.endsWith("}")) || (trimmed.startsWith("[") && trimmed.endsWith("]"))) {
      try {
        return JSON.parse(trimmed);
      } catch {
        return output;
      }
    }
  }
  return output;
}

function extractMessageText(msg: Record<string, unknown>): string {
  if (typeof msg.text === "string" && msg.text.trim()) return msg.text.trim();
  if (typeof msg.content === "string" && msg.content.trim()) return msg.content.trim();
  if (Array.isArray(msg.parts)) {
    const pieces: string[] = [];
    for (const part of msg.parts) {
      if (isPlainObject(part) && part.type === "text" && typeof part.text === "string" && part.text.trim()) {
        pieces.push(part.text.trim());
      }
    }
    if (pieces.length > 0) return pieces.join("\n");
  }
  return "";
}

/** extractAssistantText returns human-readable assistant prose from an llm node, or "" for pure tool-call shells. */
function extractAssistantText(output: unknown): string {
  if (typeof output === "string") return output.trim();
  if (Array.isArray(output)) {
    const pieces: string[] = [];
    for (const item of output) {
      if (isPlainObject(item)) {
        const text = extractMessageText(item);
        if (text) pieces.push(text);
      }
    }
    return pieces.join("\n").trim();
  }
  if (isPlainObject(output)) {
    return extractMessageText(output);
  }
  return "";
}

function countMessageToolCalls(msg: Record<string, unknown>): number {
  let count = 0;
  if (Array.isArray(msg.parts)) {
    for (const part of msg.parts) {
      if (isPlainObject(part) && part.type === "tool_call") count += 1;
    }
  }
  if (Array.isArray(msg.toolCalls)) {
    count += msg.toolCalls.length;
  }
  return count;
}

function countOutputToolCalls(output: unknown): number {
  if (Array.isArray(output)) {
    return output.reduce((sum, item) => sum + (isPlainObject(item) ? countMessageToolCalls(item) : 0), 0);
  }
  if (isPlainObject(output)) {
    return countMessageToolCalls(output);
  }
  return 0;
}

function tableNameFromArg(raw: unknown): string {
  if (typeof raw === "string") return pathBasename(raw);
  if (isPlainObject(raw)) {
    if (typeof raw.admissionPath === "string" && raw.admissionPath) return pathBasename(raw.admissionPath);
    if (typeof raw.path === "string" && raw.path) return pathBasename(raw.path);
    if (typeof raw.nodeID === "string" && raw.nodeID) return raw.nodeID;
  }
  return "";
}

function describeActivityNode(
  node: TraceNode,
  chunks: TraceNode[],
  noteText?: string,
  toolCallCount?: number,
): { title: string; detail: string; warning?: boolean } {
  if (noteText !== undefined) {
    return { title: runsText.completed, detail: truncateText(noteText, 72) };
  }

  const args = unwrapToolArgs(node.input);
  const out = unwrapToolOutput(node.output);
  const outObj = isPlainObject(out) ? out : undefined;

  if (node.kind === "log") {
    const msg = typeof args.message === "string" ? args.message : typeof node.input === "string" ? node.input : "";
    return { title: runsText.toolLogEntry, detail: msg ? truncateText(msg, 80) : node.name };
  }

  if (node.kind === "script_call") {
    return { title: runsText.toolScriptRun, detail: node.name !== "execute" ? node.name : "" };
  }

  if (node.kind === "llm") {
    if (node.name !== "llm.generate") {
      const detail = node.name && node.name !== "llm" ? node.name : "";
      if (isActiveStatus(node.status) && (toolCallCount ?? 0) === 0) {
        return { title: runsText.toolLlmThinking, detail };
      }
      if ((toolCallCount ?? 0) > 0) {
        return { title: formatMessage(runsText.toolLlmToolCalls, { count: toolCallCount ?? 0 }), detail };
      }
      return { title: runsText.toolLlmTurn, detail };
    }
    const prompt = typeof args.prompt === "string" ? truncateText(args.prompt, 56) : "";
    return { title: isActiveStatus(node.status) ? runsText.toolLlmThinking : runsText.toolLlmGenerate, detail: prompt };
  }

  switch (node.name) {
    case "doc.search": {
      const q = typeof args.q === "string" ? args.q : typeof args.query === "string" ? args.query : "";
      return { title: runsText.toolDocSearch, detail: q ? `"${truncateText(q, 48)}"` : "" };
    }
    case "doc.read": {
      const p = typeof args.path === "string" ? pathBasename(args.path) : "";
      return { title: runsText.toolDocRead, detail: p };
    }
    case "doc.list": {
      const p = typeof args.path === "string" ? args.path : typeof args.query === "string" ? `"${args.query}"` : "/";
      return { title: runsText.toolDocList, detail: truncateText(p, 56) };
    }
    case "doc.write": {
      const isMkdir = args.mkdir === true;
      const p = typeof args.path === "string" ? pathBasename(args.path) : "";
      return { title: isMkdir ? runsText.toolDocMkdir : runsText.toolDocWrite, detail: p };
    }
    case "doc.edit": {
      const p = typeof args.path === "string" ? pathBasename(args.path) : "";
      return { title: runsText.toolDocEdit, detail: p };
    }
    case "doc.manage": {
      const op = typeof args.op === "string" ? args.op : "";
      const p = typeof args.path === "string" ? pathBasename(args.path) : "";
      return { title: runsText.toolDocManage, detail: [op, p].filter(Boolean).join(" · ") };
    }
    case "table.create": {
      const op = typeof args.op === "string" ? args.op : "";
      const name = tableNameFromArg(args.table) || (typeof args.path === "string" ? pathBasename(args.path) : "");
      if (op === "drop") {
        return { title: runsText.toolTableDrop, detail: name };
      }
      if (op === "settings") {
        return { title: runsText.toolTableSettings, detail: name };
      }
      const colCount = Array.isArray(args.fields) ? args.fields.length : 0;
      const detail = colCount > 0 && name
        ? `${name}（${formatMessage(runsText.toolSummaryColumnsCount, { count: colCount })}）`
        : name;
      return { title: runsText.toolTableCreate, detail };
    }
    case "table.schema":
      return { title: runsText.toolTableSchema, detail: tableNameFromArg(args.table) };
    case "table.query": {
      const name = tableNameFromArg(args.table);
      const count = Array.isArray(outObj?.items) ? outObj.items.length : undefined;
      const detail = count !== undefined && name
        ? `${name}（${formatMessage(runsText.toolSummaryRowsMatched, { count })}）`
        : name;
      return { title: runsText.toolTableQuery, detail };
    }
    case "table.aggregate":
      return { title: runsText.toolTableAggregate, detail: tableNameFromArg(args.table) };
    case "table.upsert": {
      const name = tableNameFromArg(args.table);
      let written = 0;
      if (Array.isArray(outObj?.items)) {
        written = outObj.items.filter((it) => isPlainObject(it) && it.status === "applied").length;
      } else if (Array.isArray(args.rows)) {
        written = args.rows.length;
      } else if (Array.isArray(args.updates)) {
        written = args.updates.length;
      }
      const detail = written > 0 && name
        ? `${name}（${formatMessage(runsText.toolSummaryRowsWritten, { count: written })}）`
        : name;
      return { title: runsText.toolTableUpsert, detail };
    }
    case "table.delete":
      return { title: runsText.toolTableDelete, detail: tableNameFromArg(args.table) };
    case "table.column":
      return { title: runsText.toolTableColumn, detail: tableNameFromArg(args.table) };
    case "table.view":
      return { title: runsText.toolTableView, detail: tableNameFromArg(args.table) };
    case "table.batch":
      return { title: runsText.toolTableBatch, detail: "" };
    case "message.read": {
      const parts: string[] = [];
      if (typeof args.recent === "number" && args.recent > 0) {
        parts.push(formatMessage(runsText.toolSummaryRecentMessages, { count: args.recent }));
      } else if (typeof args.limit === "number" && args.limit > 0) {
        parts.push(formatMessage(runsText.toolSummaryRecentMessages, { count: args.limit }));
      } else if (typeof args.keyword === "string" && args.keyword) {
        parts.push(`"${truncateText(args.keyword, 32)}"`);
      }
      return { title: runsText.toolMessageRead, detail: parts.join(" · ") };
    }
    case "message.search": {
      const kw = typeof args.keyword === "string" ? args.keyword : "";
      return { title: runsText.toolMessageSearch, detail: kw ? `"${truncateText(kw, 48)}"` : "" };
    }
    case "message.estimate":
      return { title: runsText.toolMessageEstimate, detail: typeof args.sessionID === "string" ? args.sessionID : "" };
    case "analyze.map": {
      const parts: string[] = [];
      const stats = isPlainObject(outObj?.stats) ? outObj.stats : undefined;
      const chunkReportedTotal = chunks.reduce((maxTotal, c) => {
        const total = parseChunkInfo(c)?.total ?? 0;
        return total > maxTotal ? total : maxTotal;
      }, 0);
      const totalChunks =
        typeof stats?.totalChunks === "number"
          ? stats.totalChunks
          : Math.max(chunkReportedTotal, chunks.length);
      const doneChunks =
        typeof stats?.succeededChunks === "number"
          ? stats.succeededChunks
          : chunks.filter((c) => c.status === "succeeded").length;
      if (totalChunks > 0) {
        parts.push(formatMessage(runsText.toolSummaryChunksProgress, { done: doneChunks, total: totalChunks }));
      }
      const inserted = typeof outObj?.insertedRows === "number" ? outObj.insertedRows : 0;
      const updated = typeof outObj?.updatedRows === "number" ? outObj.updatedRows : 0;
      const totalWritten = inserted + updated;
      const droppedCount = typeof outObj?.droppedItems === "number" ? outObj.droppedItems : 0;
      const extractedCount =
        typeof stats?.extractedItems === "number"
          ? stats.extractedItems
          : Array.isArray(outObj?.items)
            ? outObj.items.length
            : 0;
      const hasTableTarget = Boolean(tableNameFromArg(outObj?.table) || tableNameFromArg(args.table));
      let warning = false;
      if (hasTableTarget && totalWritten > 0) {
        parts.push(formatMessage(runsText.toolSummaryItemsWritten, { count: totalWritten }));
      } else if (hasTableTarget && (extractedCount > 0 || droppedCount > 0)) {
        parts.push(formatMessage(runsText.toolSummaryZeroRowsExtracted, { extracted: Math.max(extractedCount, droppedCount) }));
        warning = true;
      } else if (hasTableTarget && typeof outObj?.insertedRows === "number") {
        parts.push(runsText.toolSummaryRowsWrittenZero);
        if (typeof stats?.failedChunks === "number" && stats.failedChunks > 0) {
          warning = true;
        }
      } else if (extractedCount > 0) {
        parts.push(formatMessage(runsText.toolSummaryItemsExtracted, { count: extractedCount }));
      } else {
        const tblName = tableNameFromArg(args.table);
        if (tblName) parts.push(tblName);
      }
      return { title: runsText.toolAnalyzeMap, detail: parts.join(" · "), warning };
    }
    case "analyze.reduce": {
      const parts: string[] = [];
      const tblName = tableNameFromArg(outObj?.table) || tableNameFromArg(args.table);
      if (tblName) parts.push(tblName);
      const coverage = isPlainObject(outObj?.coverage) ? outObj.coverage : undefined;
      const batchTotal =
        typeof coverage?.batchCount === "number"
          ? coverage.batchCount
          : chunks.length;
      const doneBatches = chunks.filter((c) => c.status === "succeeded").length;
      if (batchTotal > 0 && chunks.length > 0) {
        parts.push(formatMessage(runsText.toolSummaryChunksProgress, { done: doneBatches, total: chunks.length }));
      }
      const warning = coverage !== undefined && coverage.complete === false;
      return { title: runsText.toolAnalyzeReduce, detail: parts.join(" · "), warning };
    }
    case "analyze.summarize":
      return { title: runsText.toolAnalyzeSummarize, detail: typeof args.sessionID === "string" ? args.sessionID : "" };
    case "directory.search": {
      const kw = typeof args.keyword === "string" ? args.keyword : "";
      return { title: runsText.toolDirectorySearch, detail: kw ? `"${truncateText(kw, 40)}"` : "" };
    }
    case "identity.get":
      return { title: runsText.toolIdentityGet, detail: "" };
    case "identity.update":
      return { title: runsText.toolIdentityUpdate, detail: "" };
    case "search":
    case "catalog.search": {
      const q = typeof args.q === "string" ? args.q : typeof args.query === "string" ? args.query : "";
      return { title: runsText.toolSearchCatalog, detail: q ? `"${truncateText(q, 48)}"` : "" };
    }
    default: {
      const fallbackParam =
        (typeof args.path === "string" && pathBasename(args.path)) ||
        tableNameFromArg(args.table) ||
        (typeof args.q === "string" && `"${truncateText(args.q, 40)}"`) ||
        (typeof args.query === "string" && `"${truncateText(args.query, 40)}"`) ||
        (typeof args.keyword === "string" && `"${truncateText(args.keyword, 40)}"`) ||
        (typeof args.sessionID === "string" && args.sessionID) ||
        "";
      return { title: node.name, detail: fallbackParam };
    }
  }
}

function StatusIcon({ status, hasError, hasWarning }: { status: string; hasError?: boolean; hasWarning?: boolean }) {
  if (status === "failed" || hasError) {
    return <XCircle aria-hidden className="size-3.5 shrink-0 text-destructive" />;
  }
  if (isActiveStatus(status)) {
    return <Loader2 aria-hidden className="size-3.5 shrink-0 animate-spin text-primary" />;
  }
  if (hasWarning) {
    return <AlertTriangle aria-hidden className="size-3.5 shrink-0 text-warning" />;
  }
  return <Check aria-hidden className="size-3.5 shrink-0 text-success" />;
}

function parseChunkInfo(node: TraceNode): { index: number; total: number; isReduce?: boolean; unitKey?: string } | undefined {
  const args = unwrapToolArgs(node.input);
  const reduceMatch = /^analyze\.map\/(?:s\d+_)?unit_reduce_(.+)$/.exec(node.name);
  if (reduceMatch || args.phase === "unit_reduce") {
    const unitKey = (typeof args.unitKey === "string" && args.unitKey) || reduceMatch?.[1] || undefined;
    return {
      index: typeof args.chunkIndex === "number" ? args.chunkIndex : 1,
      total: typeof args.totalChunks === "number" ? args.totalChunks : 1,
      isReduce: true,
      unitKey,
    };
  }
  const m = /^analyze\.map\/(?:s\d+_)?(?:unit_.+_)?chunk_(\d+)_(\d+)$/.exec(node.name);
  if (m) return { index: Number(m[1]), total: Number(m[2]) };
  const reduceBatch = /^analyze\.reduce\/batch_(\d+)_(\d+)$/.exec(node.name);
  if (reduceBatch) return { index: Number(reduceBatch[1]), total: Number(reduceBatch[2]) };
  const reduceMerge = /^analyze\.reduce\/merge_(\d+)_(\d+)$/.exec(node.name);
  if (reduceMerge) {
    return { index: Number(reduceMerge[1]), total: Number(reduceMerge[2]), isReduce: true, unitKey: `merge ${reduceMerge[1]}/${reduceMerge[2]}` };
  }
  if (node.name === "analyze.reduce/consolidate") {
    return { index: 1, total: 1, isReduce: true, unitKey: "consolidate" };
  }
  if (typeof args.chunkIndex === "number" && typeof args.totalChunks === "number") {
    return { index: args.chunkIndex, total: args.totalChunks };
  }
  return undefined;
}

function NodePayloadDetails({ node, noteText }: { node: TraceNode; noteText?: string }) {
  const cleanInput = useMemo(() => {
    const args = unwrapToolArgs(node.input);
    return Object.keys(args).length > 0 ? args : node.input;
  }, [node.input]);
  const cleanOutput = useMemo(() => unwrapToolOutput(node.output), [node.output]);
  const formattedInput = useMemo(() => (cleanInput === undefined || cleanInput === null ? "" : prettyJSON(cleanInput)), [cleanInput]);
  const formattedOutput = useMemo(() => (cleanOutput === undefined || cleanOutput === null ? "" : prettyJSON(cleanOutput)), [cleanOutput]);
  const errorBanner = node.error || extractSoftReceiptError(node);

  return (
    <div className="grid min-w-0 gap-2.5 border-t border-border-subtle bg-muted/25 px-3 py-2.5 text-sm">
      {errorBanner && (
        <div role="alert" className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive wrap-anywhere">
          {errorBanner}
        </div>
      )}

      {noteText && (
        <p className="whitespace-pre-wrap text-xs leading-relaxed text-foreground wrap-anywhere">{noteText}</p>
      )}

      <div className="grid min-w-0 gap-1">
        <div className="flex items-center justify-between gap-2">
          <span className="text-[11px] font-medium text-muted-foreground">{runsText.input}</span>
          {formattedInput && (
            <CopyButton value={formattedInput} label={shared.copy} className="size-6 text-faint hover:text-foreground" />
          )}
        </div>
        {cleanInput === undefined || cleanInput === null ? (
          <span className="text-xs text-muted-foreground">{runsText.none}</span>
        ) : (
          <Code className="max-h-64 border-0 bg-muted">{formattedInput}</Code>
        )}
      </div>

      <div className="grid min-w-0 gap-1">
        <div className="flex items-center justify-between gap-2">
          <span className="text-[11px] font-medium text-muted-foreground">{runsText.output}</span>
          {formattedOutput && (
            <CopyButton value={formattedOutput} label={shared.copy} className="size-6 text-faint hover:text-foreground" />
          )}
        </div>
        {cleanOutput === undefined || cleanOutput === null ? (
          <span className="text-xs text-muted-foreground">{runsText.none}</span>
        ) : (
          <Code className="max-h-64 border-0 bg-muted">{formattedOutput}</Code>
        )}
      </div>
    </div>
  );
}

type ActivityEntry =
  | { kind: "step"; key: string; node: TraceNode; chunks: TraceNode[]; noteText?: string; toolCallCount?: number }
  | { kind: "search_group"; key: string; nodes: TraceNode[] };

function isDiscoverySearchNode(node: TraceNode): boolean {
  return node.kind === "tool" && (node.name === "search" || node.name === "catalog.search");
}

function isChunkStepNode(node: TraceNode): boolean {
  return node.kind === "step" && (node.name.startsWith("analyze.map/") || node.name.startsWith("analyze.reduce/"));
}

function buildActivityStream(nodes: TraceNode[]): ActivityEntry[] {
  const byID = new Map<string, TraceNode>();
  for (const node of nodes) byID.set(node.id, node);

  const chunksByParent = new Map<string, TraceNode[]>();
  const childToolCountByParent = new Map<string, number>();
  const attachedChunkIDs = new Set<string>();
  for (const node of nodes) {
    if (node.kind === "tool" && node.parentID) {
      childToolCountByParent.set(node.parentID, (childToolCountByParent.get(node.parentID) ?? 0) + 1);
    }
    if (isChunkStepNode(node) && node.parentID && byID.has(node.parentID)) {
      const list = chunksByParent.get(node.parentID) ?? [];
      list.push(node);
      chunksByParent.set(node.parentID, list);
      attachedChunkIDs.add(node.id);
    }
  }

  const hasChildError = (parentID: string) =>
    nodes.some((n) => n.parentID === parentID && isFailedNode(n));

  const entries: ActivityEntry[] = [];
  for (const node of nodes) {
    if (attachedChunkIDs.has(node.id)) continue;

    if (node.kind === "agent_turn") {
      if (isFailedNode(node) && !hasChildError(node.id)) {
        entries.push({ kind: "step", key: node.id, node, chunks: [] });
      }
      continue;
    }

    if (node.kind === "llm") {
      if (node.name === "llm.generate" || isFailedNode(node)) {
        entries.push({ kind: "step", key: node.id, node, chunks: [] });
        continue;
      }
      const text = extractAssistantText(node.output);
      if (text) {
        entries.push({ kind: "step", key: node.id, node, chunks: [], noteText: text });
        continue;
      }
      const toolCallCount = countOutputToolCalls(node.output) || childToolCountByParent.get(node.id) || 0;
      entries.push({ kind: "step", key: node.id, node, chunks: [], toolCallCount });
      continue;
    }

    if (isDiscoverySearchNode(node)) {
      const prev = entries.at(-1);
      if (prev?.kind === "search_group") {
        prev.nodes.push(node);
      } else {
        entries.push({ kind: "search_group", key: node.id, nodes: [node] });
      }
      continue;
    }

    entries.push({
      kind: "step",
      key: node.id,
      node,
      chunks: chunksByParent.get(node.id) ?? [],
    });
  }

  return entries.map((entry) =>
    entry.kind === "search_group" && entry.nodes.length === 1
      ? { kind: "step", key: entry.nodes[0].id, node: entry.nodes[0], chunks: [] }
      : entry,
  );
}

function ActivityStepRow({
  node,
  chunks,
  noteText,
  toolCallCount,
  runFailed = false,
  liveNow,
}: {
  node: TraceNode;
  chunks: TraceNode[];
  noteText?: string;
  toolCallCount?: number;
  runFailed?: boolean;
  liveNow?: number;
}) {
  const failed = isFailedNode(node);
  const active = isActiveStatus(node.status);
  const firstFailedChunk = chunks.find(isFailedNode);
  const hasFailedChunk = Boolean(firstFailedChunk);
  const [toggled, setToggled] = useState<boolean | undefined>(undefined);
  const expanded = toggled ?? (runFailed && failed);
  const [selectedChunkID, setSelectedChunkID] = useState<string | null | undefined>(undefined);
  const [chunksToggled, setChunksToggled] = useState<boolean | undefined>(undefined);
  const chunksExpanded = chunksToggled ?? (chunks.length <= 12 || hasFailedChunk);
  const effectiveSelectedChunkID =
    selectedChunkID === undefined ? (runFailed ? firstFailedChunk?.id : undefined) : selectedChunkID ?? undefined;

  const { title, detail, warning } = useMemo(
    () => describeActivityNode(node, chunks, noteText, toolCallCount),
    [node, chunks, noteText, toolCallCount],
  );
  const duration = nodeDuration(node, liveNow);
  const selectedChunk = chunks.find((c) => c.id === effectiveSelectedChunkID);

  return (
    <li
      data-activity-node={node.id}
      data-activity-note={noteText !== undefined ? node.id : undefined}
      data-activity-warning={warning ? "true" : undefined}
      className={cn(
        "min-w-0 rounded-control transition-colors",
        (failed || hasFailedChunk) ? "bg-destructive-soft/15" : warning && "bg-warning-soft/20",
      )}
    >
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => setToggled(!expanded)}
        className="flex w-full min-w-0 items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs transition-colors hover:bg-hover"
      >
        {active ? (
          <StatusIcon status={node.status} hasError={failed} hasWarning={warning} />
        ) : node.kind === "log" ? (
          <ScrollText aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        ) : node.kind === "llm" && noteText === undefined ? (
          <Sparkles aria-hidden className="size-3.5 shrink-0 text-primary" />
        ) : (
          <StatusIcon status={node.status} hasError={failed} hasWarning={warning} />
        )}
        <span className="shrink-0 font-medium text-foreground">{title}</span>
        {detail && (
          <>
            <span aria-hidden className="shrink-0 text-faint">·</span>
            <span className={cn("min-w-0 flex-1 truncate", warning ? "font-medium text-warning" : "text-muted-foreground")} title={detail}>
              {detail}
            </span>
          </>
        )}
        {!detail && <span className="min-w-0 flex-1" />}
        {duration && (
          <span className="shrink-0 text-[11px] text-muted-foreground tabular whitespace-nowrap">
            {duration}
          </span>
        )}
        {expanded ? (
          <ChevronDown aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        ) : (
          <ChevronRight aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        )}
      </button>

      {chunks.length > 0 && (
        <div className="ml-5 border-l border-border-subtle pl-3 py-1.5">
          <div className="flex flex-wrap items-center gap-1.5">
            {chunks.length > 12 && (
              <button
                type="button"
                onClick={() => setChunksToggled(!chunksExpanded)}
                className="inline-flex items-center gap-1 rounded-chip border bg-background px-2 py-0.5 text-[11px] font-medium text-muted-foreground hover:bg-hover hover:text-foreground"
              >
                <Layers aria-hidden className="size-3" />
                {chunksExpanded
                  ? runsText.hideChunks
                  : formatMessage(runsText.showChunks, { count: chunks.length })}
              </button>
            )}
            {chunksExpanded &&
              chunks.map((chunk, idx) => {
                const info = parseChunkInfo(chunk);
                const chunkFailed = isFailedNode(chunk);
                const isSelected = effectiveSelectedChunkID === chunk.id;
                const cDur = nodeDuration(chunk, liveNow);
                const label = info?.isReduce
                  ? (info.unitKey
                      ? formatMessage(runsText.reduceBadgeLabelWithKey, { key: info.unitKey })
                      : runsText.reduceBadgeLabel)
                  : formatMessage(runsText.chunkBadgeLabel, {
                      index: info?.index ?? idx + 1,
                      total: info?.total ?? chunks.length,
                    });
                return (
                  <button
                    key={chunk.id}
                    type="button"
                    data-activity-chunk={chunk.id}
                    aria-pressed={isSelected}
                    onClick={() => setSelectedChunkID(isSelected ? null : chunk.id)}
                    className={cn(
                      "inline-flex items-center gap-1.5 rounded-chip border px-2 py-0.5 text-[11px] tabular transition-colors",
                      isSelected
                        ? "border-primary bg-primary-soft text-foreground"
                        : chunkFailed
                          ? "border-destructive/40 bg-destructive-soft/60 text-destructive hover:bg-destructive-soft"
                          : "border-border-subtle bg-muted/40 text-muted-foreground hover:bg-hover hover:text-foreground",
                    )}
                  >
                    <StatusIcon status={chunk.status} hasError={chunkFailed} />
                    <span>{label}</span>
                    {cDur && <span className="opacity-75">{cDur}</span>}
                  </button>
                );
              })}
          </div>
          {selectedChunk && (
            <div className="mt-2 overflow-hidden rounded-control border border-border-subtle">
              <NodePayloadDetails key={selectedChunk.id} node={selectedChunk} />
            </div>
          )}
        </div>
      )}

      {expanded && (
        <div className="ml-5 mt-1 mb-2 overflow-hidden rounded-control border border-border-subtle">
          <NodePayloadDetails node={node} noteText={noteText} />
        </div>
      )}
    </li>
  );
}

function SearchDiscoveryGroup({ nodes, runFailed = false, liveNow }: { nodes: TraceNode[]; runFailed?: boolean; liveNow?: number }) {
  const failedCount = nodes.filter(isFailedNode).length;
  const hasFailure = failedCount > 0;
  const active = nodes.some((n) => isActiveStatus(n.status));
  const [toggled, setToggled] = useState<boolean | undefined>(undefined);
  const open = toggled ?? (runFailed && hasFailure);
  const totalMs = nodes.reduce((acc, n) => acc + (n.durationMs ?? 0), 0);

  return (
    <li data-activity-search-group className={cn("min-w-0 rounded-control", hasFailure && "bg-destructive-soft/15")}>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setToggled(!open)}
        className="flex w-full min-w-0 items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
      >
        {active ? (
          <Loader2 aria-hidden className="size-3.5 shrink-0 animate-spin text-primary" />
        ) : (
          <Search aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        )}
        <span className="min-w-0 flex-1 truncate">
          {formatMessage(runsText.toolDiscoveryFolded, { count: nodes.length })}
        </span>
        {failedCount > 0 && (
          <span className="shrink-0 text-destructive">
            {formatMessage(runsText.toolDiscoveryFailedSuffix, { count: failedCount })}
          </span>
        )}
        {totalMs > 0 && (
          <span className="shrink-0 text-[11px] tabular opacity-80">{formatDurationMs(totalMs)}</span>
        )}
        {open ? (
          <ChevronDown aria-hidden className="size-3.5 shrink-0" />
        ) : (
          <ChevronRight aria-hidden className="size-3.5 shrink-0" />
        )}
      </button>
      {open && (
        <ol className="ml-5 grid gap-0.5 border-l border-border-subtle pl-2 py-1">
          {nodes.map((node) => (
            <ActivityStepRow key={node.id} node={node} chunks={[]} runFailed={runFailed} liveNow={liveNow} />
          ))}
        </ol>
      )}
    </li>
  );
}

/** RunTraceSection renders a borderless, collapsible Claude/ChatGPT-style execution process stream. */
export function RunTraceSection({
  nodes,
  defaultExpanded = true,
  runStatus,
  runDuration,
  liveNow: externalLiveNow,
}: {
  nodes: TraceNode[];
  defaultExpanded?: boolean;
  runStatus?: string;
  runDuration?: string;
  liveNow?: number;
}) {
  const activity = useMemo(() => buildActivityStream(nodes), [nodes]);
  const hasActiveNode = useMemo(() => nodes.some((n) => isActiveStatus(n.status)), [nodes]);
  const internalLiveNow = useLiveNow(externalLiveNow === undefined && hasActiveNode);
  const liveNow = externalLiveNow ?? internalLiveNow;
  const [userExpanded, setUserExpanded] = useState<boolean | undefined>(undefined);
  const expanded = userExpanded ?? defaultExpanded;

  const isRunning = isActiveStatus(runStatus) || hasActiveNode;
  const isFailed = runStatus === "failed";
  const summaryStatus = isRunning ? "running" : isFailed ? "failed" : "succeeded";
  const stepCount = activity.length;
  const stepLabel =
    stepCount === 1
      ? runsText.processStepCountOne
      : formatMessage(runsText.processStepCount, { count: stepCount });
  const summaryParts = [
    runsText.executionProcess,
    ...(isRunning ? [runsText.processInProgress] : []),
    ...(stepCount > 0 ? [stepLabel] : []),
    ...(runDuration ? [runDuration] : []),
  ];

  if (nodes.length === 0 || activity.length === 0) {
    if (!isRunning) return null;
    return (
      <section aria-label={runsText.traceTimeline} className="grid min-w-0 gap-2">
        <div className="flex items-center gap-2 py-1 text-xs text-muted-foreground">
          <Loader2 aria-hidden className="size-3.5 shrink-0 animate-spin text-primary" />
          <span>{runsText.executionProcess}</span>
          <span aria-hidden className="text-faint">·</span>
          <span>{runsText.processInProgress}</span>
          {runDuration && (
            <>
              <span aria-hidden className="text-faint">·</span>
              <span className="tabular">{runDuration}</span>
            </>
          )}
        </div>
      </section>
    );
  }

  return (
    <section aria-label={runsText.traceTimeline} data-activity-process className="grid min-w-0 gap-1.5">
      <button
        type="button"
        data-activity-toggle
        data-activity-status={summaryStatus}
        aria-expanded={expanded}
        onClick={() => setUserExpanded(!expanded)}
        className="group flex w-fit max-w-full min-w-0 items-center gap-2 rounded-control px-2 py-1.5 -ml-2 text-left text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
      >
        <StatusIcon status={summaryStatus} hasError={!isRunning && isFailed} />
        <span className="min-w-0 truncate font-medium text-foreground/90 tabular">
          {summaryParts.join(" · ")}
        </span>
        {expanded ? (
          <ChevronDown aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        ) : (
          <ChevronRight aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        )}
      </button>

      {expanded && (
        <ol
          className="ml-1.5 grid gap-0.5 border-l-2 border-border-subtle pl-3 py-0.5"
          data-activity-stream
        >
          {activity.map((item) => {
            if (item.kind === "search_group") {
              return <SearchDiscoveryGroup key={item.key} nodes={item.nodes} runFailed={isFailed} liveNow={liveNow} />;
            }
            return (
              <ActivityStepRow
                key={item.key}
                node={item.node}
                chunks={item.chunks}
                noteText={item.noteText}
                toolCallCount={item.toolCallCount}
                runFailed={isFailed}
                liveNow={liveNow}
              />
            );
          })}
        </ol>
      )}
    </section>
  );
}
