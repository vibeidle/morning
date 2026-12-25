import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { Check, ChevronDown, ChevronLeft, ChevronRight, Copy, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { TurnReceiptsPanel } from "@/components/chat-workspace-result";
import { Button } from "@/components/ui/button";
import { LoadError } from "@/components/ui/display";
import { client, unwrap, type Message, type Submessage, type SubmessagePage } from "@/lib/api";
import { originalCall, type CallBlock, type OriginalCall } from "@/lib/chat-workspace-history";
import { copyTextToClipboard } from "@/lib/clipboard";
import { CursorTracker } from "@/lib/query";
import { blockDuration, conciseToolError, turnPayloadOf, turnRefsOf, type Row } from "@/lib/turn";
import { cn, formatRelative, formatSpan, prettyJSON } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

export type SettledTurnEntry = {
  index: number;
  row: Extract<Row, { type: "turn" }>;
  promptText: string;
  timeLabel: string;
};

type PeekTab = "trace" | "receipt" | "usage" | "raw";

type BlockData = CallBlock & {
  error?: string;
  kind?: unknown;
  title?: string;
  startedAt?: string;
  finishedAt?: string;
  durationMs?: number;
};

function blockLabel(block: Submessage): { title: string; tool?: string; detail?: string; failed: boolean } {
  const data = (block.data ?? {}) as BlockData;
  if (block.type === "reasoning") {
    return {
      title: assistantText.thinking,
      tool: "reasoning",
      detail: block.content ? block.content.slice(0, 140) : undefined,
      failed: false,
    };
  }
  if (block.type === "compaction") {
    return {
      title: assistantText.contextCompacted,
      tool: "compaction",
      detail: block.content?.slice(0, 140),
      failed: false,
    };
  }
  if (block.type === "notice") {
    return {
      title: shared.notice,
      tool: "notice",
      detail: block.content,
      failed: false,
    };
  }
  if (block.type === "text") {
    return {
      title: assistantText.message,
      tool: "text",
      detail: block.content?.slice(0, 140),
      failed: false,
    };
  }
  const failed = block.status === "failed" || block.status === "canceled" || block.status === "interrupted";
  const detail = data.error || (typeof data.output === "string" ? data.output.slice(0, 160) : undefined);
  return {
    title: data.title || data.name || assistantText.tools,
    tool: data.name,
    detail,
    failed,
  };
}

export function extractSettledTurns(rows: readonly Row[]): SettledTurnEntry[] {
  const userByID = new Map<string, Message>();
  for (const row of rows) {
    if (row.type === "user") userByID.set(row.id, row.message);
  }
  const settled: SettledTurnEntry[] = [];
  let prevUserText = "";
  for (const row of rows) {
    if (row.type === "user") {
      prevUserText = row.message.content ?? "";
      continue;
    }
    if (row.type !== "turn") continue;
    const status = row.message.status ?? "";
    if (!status || status === "running" || status === "awaiting_input") continue;
    const trigger = row.message.replyTo ? userByID.get(row.message.replyTo) : undefined;
    const promptText = (trigger?.content || prevUserText || row.message.content || "").trim();
    settled.push({
      index: settled.length + 1,
      row,
      promptText,
      timeLabel: formatRelative(row.message.time) || "",
    });
  }
  return settled;
}

const readOnlyToolNames = new Set([
  "doc.read",
  "doc.search",
  "doc.list",
  "table.read",
  "table.query",
  "table.schema",
  "table.aggregate",
  "table.outputSchema",
  "table.list",
  "channel.history",
  "channel.search",
  "channel.list",
  "channel.read",
  "message.search",
  "messages.search",
  "message.list",
  "messages.list",
  "cache.history",
  "outbox.list",
  "outbox.get",
  "outbox.read",
  "automation.list",
  "automation.get",
  "automation.read",
  "directory.search",
  "directory.list",
  "identity.search",
  "identity.list",
  "model.list",
  "skill.list",
  "skill.read",
  "plugin.list",
  "search",
  "current_time",
  "ask_user",
]);

function isKnownReadOnlyTool(name: string, kind: unknown): boolean {
  if (!name) return false;
  if (readOnlyToolNames.has(name)) return true;
  if (kind === "read" || kind === "search") return true;
  return false;
}

function PeekCodeSection({ label, value, failed }: { label: string; value: string; failed?: boolean }) {
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between gap-2">
        <span className="text-[11px] font-medium text-faint">{label}</span>
        <CopyButton value={value} label={shared.copy} className="size-6 text-faint hover:text-foreground" />
      </div>
      <pre
        className={cn(
          "m-0 max-h-64 overflow-auto rounded-[7px] border border-border-subtle bg-background px-2.5 py-2 font-mono text-[11.5px] leading-[1.55] whitespace-pre-wrap break-all",
          failed ? "text-destructive" : "text-muted-foreground",
        )}
      >
        {value}
      </pre>
    </div>
  );
}

function TraceStepRow({ block, index }: { block: Submessage; index: number }) {
  const [open, setOpen] = useState(false);
  const info = blockLabel(block);
  const dur = blockDuration(block);
  const data = (block.data ?? {}) as BlockData;
  const formattedInput = useMemo(() => {
    if (data.arguments === undefined || data.arguments === null || data.arguments === "") return "";
    return prettyJSON(data.arguments);
  }, [data.arguments]);
  const formattedOutput = useMemo(() => {
    if (block.type === "tool") {
      if (data.output === undefined || data.output === null || data.output === "") return "";
      return prettyJSON(data.output);
    }
    return block.content ? prettyJSON(block.content) : "";
  }, [block.content, block.type, data.output]);
  const errorText = data.error ?? "";
  const hasDetail = Boolean(formattedInput || formattedOutput || errorText);
  const collapsedPreview = info.failed && errorText ? conciseToolError(errorText) : info.detail;

  return (
    <li className="border-t border-border-subtle py-2 first:border-t-0">
      <button
        type="button"
        aria-expanded={hasDetail ? open : undefined}
        disabled={!hasDetail}
        onClick={() => hasDetail && setOpen((v) => !v)}
        className="flex w-full min-w-0 items-center gap-2 rounded-[6px] py-0.5 text-left outline-none transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default"
      >
        <span className="w-4 shrink-0 text-xs text-faint tabular">{index + 1}</span>
        {hasDetail ? (
          <ChevronRight
            className={cn("size-3 shrink-0 text-faint transition-transform", open && "rotate-90")}
            aria-hidden
          />
        ) : null}
        <span className="min-w-0 truncate text-[13px] text-foreground">{info.title}</span>
        {info.tool && (
          <span className="shrink-0 font-mono text-[11px] text-faint">{info.tool}</span>
        )}
        {dur && (
          <span className="ml-auto shrink-0 text-xs text-muted-foreground tabular">{dur}</span>
        )}
      </button>
      {!open && collapsedPreview && (
        <div
          className={cn(
            "mt-0.5 ml-6 line-clamp-2 text-xs leading-[17px] wrap-anywhere",
            info.failed ? "text-destructive" : "text-muted-foreground",
          )}
        >
          {collapsedPreview}
        </div>
      )}
      {open && hasDetail && (
        <div className="mt-2 ml-6 space-y-2.5">
          {formattedInput && <PeekCodeSection label={assistantText.input} value={formattedInput} />}
          {errorText && <PeekCodeSection label={assistantText.error} value={errorText} failed />}
          {formattedOutput && (
            <PeekCodeSection
              label={block.type === "tool" ? assistantText.output : assistantText.message}
              value={formattedOutput}
              failed={info.failed && !errorText}
            />
          )}
        </div>
      )}
    </li>
  );
}

export function ChatRunDetailsPeek({
  open,
  sessionID,
  turns,
  initialTurnID,
  returnFocusSelector,
  onClose,
}: {
  open: boolean;
  sessionID: string;
  turns: readonly SettledTurnEntry[];
  initialTurnID?: string;
  returnFocusSelector?: string;
  onClose: () => void;
}) {
  useLocale();
  const [selectedID, setSelectedID] = useState<string | undefined>(initialTurnID);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [tab, setTab] = useState<PeekTab>("trace");
  const [copiedRaw, setCopiedRaw] = useState(false);
  const pickerButtonRef = useRef<HTMLButtonElement>(null);
  const wasOpen = useRef(false);
  const pageTracker = useRef(new CursorTracker("after"));

  useEffect(() => {
    if (open && !wasOpen.current) {
      const target = initialTurnID && turns.some((t) => t.row.id === initialTurnID)
        ? initialTurnID
        : turns.at(-1)?.row.id;
      setSelectedID(target);
      setPickerOpen(false);
      requestAnimationFrame(() => pickerButtonRef.current?.focus());
    } else if (!open && wasOpen.current && returnFocusSelector) {
      requestAnimationFrame(() => {
        document.querySelector<HTMLElement>(returnFocusSelector)?.focus();
      });
    }
    wasOpen.current = open;
  }, [open, initialTurnID, turns, returnFocusSelector]);

  useEffect(() => {
    if (!open) return;
    if (selectedID && turns.some((t) => t.row.id === selectedID)) return;
    setSelectedID(turns.at(-1)?.row.id);
  }, [open, selectedID, turns]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      event.preventDefault();
      if (pickerOpen) {
        setPickerOpen(false);
        pickerButtonRef.current?.focus();
      } else {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, pickerOpen, onClose]);

  const activeIndex = useMemo(() => {
    if (!turns.length) return -1;
    const found = turns.findIndex((t) => t.row.id === selectedID);
    return found >= 0 ? found : turns.length - 1;
  }, [turns, selectedID]);

  const activeTurn = activeIndex >= 0 ? turns[activeIndex] : undefined;
  const activeMessage = activeTurn?.row.message;
  const queryClient = useQueryClient();

  const blocksQuery = useInfiniteQuery({
    queryKey: ["submessages", undefined, sessionID, activeMessage?.id ?? "", activeMessage?.status ?? ""],
    initialPageParam: undefined as string | undefined,
    enabled: open && Boolean(activeMessage?.id),
    staleTime: Infinity,
    queryFn: async ({ pageParam }) => {
      const page = await unwrap<SubmessagePage>(
        client.GET("/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages", {
          params: { path: { sessionID, messageID: activeMessage!.id }, query: { after: pageParam, limit: 100 } },
        }),
      );
      if (!pageParam) pageTracker.current.reset();
      return pageTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  useEffect(() => {
    pageTracker.current.reset();
    setCopiedRaw(false);
  }, [activeMessage?.id, queryClient]);

  useEffect(() => {
    if (!open || (tab !== "receipt" && tab !== "raw")) return;
    if (!blocksQuery.hasNextPage || blocksQuery.isFetchingNextPage || blocksQuery.error) return;
    void blocksQuery.fetchNextPage();
  }, [open, tab, blocksQuery.hasNextPage, blocksQuery.isFetchingNextPage, blocksQuery.error, blocksQuery]);

  const blocks = useMemo(
    () => blocksQuery.data?.pages.flatMap((page) => page.items ?? []) ?? [],
    [blocksQuery.data],
  );

  const traceSteps = useMemo(
    () => blocks.filter((b) => b.type !== "text"),
    [blocks],
  );

  const { auditCalls, hasUnknownSideEffectTools } = useMemo(() => {
    if (!activeMessage) return { auditCalls: [] as OriginalCall[], hasUnknownSideEffectTools: false };
    const admitted = turnRefsOf(activeMessage.payload).runIDs;
    const meta = turnPayloadOf(activeMessage.payload);
    const seen = new Set<string>();
    const out: OriginalCall[] = [];
    let unknownSideEffect = false;
    const dedupKey = (fallback: string, call: OriginalCall) =>
      call.outbox?.outboxID
        ? `outbox:${call.outbox.outboxID}`
        : call.runID
          ? `run:${call.runID}`
          : call.scriptID
            ? `script:${call.scriptID}`
            : call.writes[0]?.id
              ? `write:${call.writes[0].id}`
              : fallback;
    const pushCall = (fallbackKey: string, call?: OriginalCall) => {
      if (!call) return false;
      if (call.name === "doc.read" || call.name === "table.aggregate" || call.name === "table.outputSchema") return true;
      const key = dedupKey(fallbackKey, call);
      if (seen.has(key)) return true;
      seen.add(key);
      out.push(call);
      return true;
    };
    for (const block of blocks) {
      if (block.type !== "tool") continue;
      const data = (block.data ?? {}) as BlockData;
      const call = originalCall({ ...data, step: block.step }, block.status, admitted);
      const handled = pushCall(block.id ?? `${block.position}`, call);
      if (!handled && !isKnownReadOnlyTool(data.name ?? "", data.kind)) {
        unknownSideEffect = true;
      }
    }
    for (const card of meta.callCards) {
      const call = originalCall(card, card.status ?? activeMessage.status, admitted);
      pushCall(card.blockID, call);
    }
    if (out.length === 0 && !blocksQuery.isPending && blocks.length === 0 && meta.toolSummary) {
      for (const item of meta.toolSummary.items) {
        if (!isKnownReadOnlyTool(item.name, item.kind)) {
          unknownSideEffect = true;
        }
      }
    }
    return { auditCalls: out, hasUnknownSideEffectTools: unknownSideEffect };
  }, [activeMessage, blocks, blocksQuery.isPending]);

  if (!open || !activeTurn || !activeMessage) return null;

  const { turn } = activeTurn.row;
  const payloadMeta = turnPayloadOf(activeMessage.payload);
  const totalTools = payloadMeta.toolSummary?.totalTools ?? turn.stats?.tools ?? 0;
  const failedTools = payloadMeta.toolSummary?.failedTools ?? turn.stats?.failedTools ?? 0;
  const metaParts = [
    formatSpan(turn.durationMs),
    totalTools > 0 ? formatMessage(assistantText.metaToolCalls, { count: totalTools }) : "",
    failedTools > 0
      ? formatMessage(
          activeMessage.status === "succeeded" ? assistantText.healedSuffix : assistantText.failedSuffix,
          { count: failedTools },
        )
      : "",
  ].filter(Boolean);

  const usageRows: Array<[string, string]> = [];
  if (turn.model) usageRows.push([assistantText.model, turn.model]);
  if (turn.usage) {
    const cachePct =
      turn.usage.input > 0 && turn.usage.cacheRead > 0
        ? Math.round((turn.usage.cacheRead / turn.usage.input) * 100)
        : 0;
    const inputText = cachePct > 0
      ? `${turn.usage.input.toLocaleString()} tokens (${formatMessage(assistantText.usageCached, { percent: cachePct })})`
      : `${turn.usage.input.toLocaleString()} tokens`;
    usageRows.push([assistantText.usageInput, inputText]);
    usageRows.push([assistantText.usageOutput, `${turn.usage.output.toLocaleString()} tokens`]);
    if (turn.usage.reasoning > 0) {
      usageRows.push([assistantText.usageReasoning, `${turn.usage.reasoning.toLocaleString()} tokens`]);
    }
  }
  if (totalTools > 0) {
    const toolsText =
      failedTools > 0
        ? activeMessage.status === "succeeded"
          ? formatMessage(assistantText.usageToolsWithHealed, { count: totalTools, healed: failedTools })
          : formatMessage(assistantText.usageToolsWithFailed, { count: totalTools, failed: failedTools })
        : formatMessage(assistantText.usageToolsSummary, { count: totalTools });
    usageRows.push([assistantText.usageTools, toolsText]);
  }
  usageRows.push([assistantText.usageTotalDuration, formatSpan(turn.durationMs)]);

  const rawJson = JSON.stringify(
    {
      turn: activeTurn.index,
      messageID: activeMessage.id,
      status: activeMessage.status,
      summary: turn,
      toolSummary: payloadMeta.toolSummary,
      blocks,
    },
    null,
    2,
  );

  const tabs: Array<{ id: PeekTab; label: string }> = [
    { id: "trace", label: assistantText.tabTrace },
    { id: "receipt", label: assistantText.tabReceipt },
    { id: "usage", label: assistantText.tabUsage },
    { id: "raw", label: assistantText.tabRaw },
  ];

  return (
    <aside
      aria-label={assistantText.executionDetails}
      data-run-details-peek=""
      className="absolute inset-y-0 right-0 z-20 flex w-[min(var(--peek-width),100%)] flex-col border-l border-border-subtle bg-card text-card-foreground shadow-peek motion-safe:animate-in motion-safe:slide-in-from-right-6 motion-safe:fade-in-0 motion-safe:duration-200"
    >
      <div className="relative flex h-12 shrink-0 items-center gap-1 border-b border-border-subtle pr-2 pl-2.5">
        <button
          ref={pickerButtonRef}
          type="button"
          aria-expanded={pickerOpen}
          aria-haspopup="listbox"
          aria-label={assistantText.selectTurn}
          onClick={() => setPickerOpen((v) => !v)}
          className="inline-flex h-8 items-center gap-1.5 rounded-[7px] px-2 text-[13px] font-semibold text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
        >
          <span>{formatMessage(assistantText.turnLabel, { n: activeTurn.index })}</span>
          {activeTurn.timeLabel && (
            <span className="font-normal text-faint tabular">{activeTurn.timeLabel}</span>
          )}
          <ChevronDown className="size-3.5 text-faint" aria-hidden />
        </button>
        <span className="flex-1" />
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={assistantText.previousTurn}
          title={assistantText.previousTurn}
          disabled={activeIndex <= 0}
          onClick={() => {
            if (activeIndex > 0) setSelectedID(turns[activeIndex - 1].row.id);
            setPickerOpen(false);
          }}
        >
          <ChevronLeft className="size-4" aria-hidden />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={assistantText.nextTurn}
          title={assistantText.nextTurn}
          disabled={activeIndex >= turns.length - 1}
          onClick={() => {
            if (activeIndex < turns.length - 1) setSelectedID(turns[activeIndex + 1].row.id);
            setPickerOpen(false);
          }}
        >
          <ChevronRight className="size-4" aria-hidden />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={assistantText.closeDetails}
          title={assistantText.closeDetails}
          onClick={onClose}
        >
          <X className="size-4" aria-hidden />
        </Button>

        {pickerOpen && (
          <div
            role="listbox"
            aria-label={assistantText.selectTurn}
            className="absolute top-11 left-2 z-10 max-h-72 w-[min(380px,calc(100%-16px))] overflow-y-auto rounded-[10px] border border-border bg-popover p-1 shadow-popover"
          >
            {turns.map((item) => {
              const selected = item.row.id === activeTurn.row.id;
              return (
                <button
                  key={item.row.id}
                  type="button"
                  role="option"
                  aria-selected={selected}
                  onClick={() => {
                    setSelectedID(item.row.id);
                    setPickerOpen(false);
                  }}
                  className={cn(
                    "flex h-[34px] w-full items-center gap-2.5 rounded-[6px] px-2.5 text-left transition-colors hover:bg-hover",
                    selected && "bg-active",
                  )}
                >
                  <span className="w-5 shrink-0 text-xs text-faint tabular">{item.index}</span>
                  <span className="min-w-0 flex-1 truncate text-[13px] text-foreground">
                    {item.promptText || formatMessage(assistantText.turnLabel, { n: item.index })}
                  </span>
                  {item.timeLabel && (
                    <span className="shrink-0 text-xs text-faint tabular">{item.timeLabel}</span>
                  )}
                </button>
              );
            })}
          </div>
        )}
      </div>

      <div className="shrink-0 px-[18px] pt-2.5">
        <div className="truncate text-[13px] text-foreground">
          {activeTurn.promptText || formatMessage(assistantText.turnLabel, { n: activeTurn.index })}
        </div>
        <div className="mt-0.5 text-xs text-faint tabular">{metaParts.join(" · ")}</div>
      </div>

      <div
        role="tablist"
        aria-label={assistantText.executionDetails}
        className="mx-[18px] mt-3 flex shrink-0 gap-0.5 rounded-[8px] bg-muted p-0.5"
      >
        {tabs.map((item) => {
          const active = tab === item.id;
          return (
            <button
              key={item.id}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => setTab(item.id)}
              className={cn(
                "h-[26px] flex-1 rounded-[6px] text-xs transition-colors",
                active
                  ? "bg-popover text-foreground shadow-xs"
                  : "text-muted-foreground hover:text-foreground",
              )}
            >
              {item.label}
            </button>
          );
        })}
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-[18px] pt-2.5 pb-5">
        {tab === "trace" && (
          <div>
            {blocksQuery.isPending && (
              <p role="status" className="py-2 text-xs text-muted-foreground">
                {assistantText.loadingActivity}
              </p>
            )}
            {blocksQuery.error && (
              <LoadError
                resource="agentEntry"
                error={blocksQuery.error}
                onRetry={() => (blocksQuery.isFetchNextPageError ? blocksQuery.fetchNextPage() : blocksQuery.refetch())}
              />
            )}
            {!blocksQuery.isPending && !blocksQuery.error && traceSteps.length === 0 && (
              <p className="py-2 text-[13px] text-faint">{assistantText.noRecordedSteps}</p>
            )}
            {traceSteps.length > 0 && (
              <ol key={activeTurn.row.id} className="m-0 list-none p-0">
                {traceSteps.map((block, index) => (
                  <TraceStepRow key={block.id ?? `${block.type}-${index}`} block={block} index={index} />
                ))}
              </ol>
            )}
            {!blocksQuery.error && blocksQuery.hasNextPage && (
              <Button
                variant="ghost"
                size="sm"
                className="mt-2"
                disabled={blocksQuery.isFetchingNextPage}
                onClick={() => void blocksQuery.fetchNextPage()}
              >
                {blocksQuery.isFetchingNextPage ? assistantText.loading : assistantText.loadMore}
              </Button>
            )}
          </div>
        )}

        {tab === "receipt" && (
          <div>
            {(blocksQuery.isPending || blocksQuery.isFetchingNextPage || (blocksQuery.hasNextPage && !blocksQuery.error)) ? (
              <p role="status" className="py-2 text-xs text-muted-foreground">
                {assistantText.loading}
              </p>
            ) : (
              <>
                {blocksQuery.error && (
                  <div className="mb-2">
                    <LoadError
                      resource="agentEntry"
                      error={blocksQuery.error}
                      onRetry={() => (blocksQuery.isFetchNextPageError ? blocksQuery.fetchNextPage() : blocksQuery.refetch())}
                    />
                  </div>
                )}
                <TurnReceiptsPanel
                  calls={auditCalls}
                  hasIncompletePages={Boolean(blocksQuery.error || blocksQuery.hasNextPage)}
                  changedFileCount={turn.changedFileCount}
                  hasUnknownSideEffectTools={hasUnknownSideEffectTools}
                />
              </>
            )}
          </div>
        )}

        {tab === "usage" && (
          <div className="grid grid-cols-[80px_minmax(0,1fr)] gap-x-3 gap-y-2 pt-1.5">
            {usageRows.map(([k, v]) => (
              <div key={k} className="contents">
                <span className="text-xs leading-5 text-faint">{k}</span>
                <span className="text-[13px] leading-5 text-foreground tabular wrap-anywhere">{v}</span>
              </div>
            ))}
          </div>
        )}

        {tab === "raw" && (() => {
          const rawLoading = blocksQuery.isPending || blocksQuery.isFetchingNextPage || (blocksQuery.hasNextPage && !blocksQuery.error);
          const rawIncomplete = rawLoading || Boolean(blocksQuery.error) || Boolean(blocksQuery.hasNextPage);
          return (
            <div>
              {rawLoading && (
                <p role="status" className="pb-2 text-xs text-muted-foreground">
                  {assistantText.loading}
                </p>
              )}
              {blocksQuery.error && (
                <div className="mb-2">
                  <LoadError
                    resource="agentEntry"
                    error={blocksQuery.error}
                    onRetry={() => (blocksQuery.isFetchNextPageError ? blocksQuery.fetchNextPage() : blocksQuery.refetch())}
                  />
                </div>
              )}
              <div className="flex justify-end py-1 pb-2">
                <button
                  type="button"
                  disabled={rawIncomplete}
                  aria-label={assistantText.copyJson}
                  onClick={async () => {
                    if (rawIncomplete) return;
                    try {
                      await copyTextToClipboard(rawJson);
                      setCopiedRaw(true);
                      window.setTimeout(() => setCopiedRaw(false), 1500);
                    } catch {
                      toast.error(shared.copyFailed);
                    }
                  }}
                  className="inline-flex h-[26px] items-center gap-1.5 rounded-[6px] border border-border bg-transparent px-2 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none disabled:pointer-events-none disabled:opacity-50"
                >
                  {copiedRaw ? <Check className="size-3.5" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
                  <span>{copiedRaw ? shared.copied : assistantText.copyJson}</span>
                </button>
              </div>
              <pre className="m-0 rounded-[8px] border border-border-subtle bg-background p-3 font-mono text-[11.5px] leading-[1.6] whitespace-pre-wrap break-all text-muted-foreground">
                {rawJson}
              </pre>
            </div>
          );
        })()}
      </div>
    </aside>
  );
}
