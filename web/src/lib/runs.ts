import { runsText } from "@/locales/runs";
import { client, unwrap, type Run, type RunDetail, type RunGap, type RunsResp, type RunTrace } from "./api";
import { object } from "./workspace";
import { shared } from "@/locales/shared";
import { rawResponse, unwrapWorkspace } from "./workspace-values";
import { parseWithFieldSource, type Sourced } from "./source-json";
import { queryOptions, useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";
import { useEvents, type CloudEvent } from "./events";
import { acquireSharedLiveRefresher, type CoalescedLiveRefresher } from "./live-cache";
import { compact, retryPage } from "./query";

export type RunGroupID = "active" | "failed" | "done";
export type RunsStatusFilter = "all" | RunGroupID;

export const RUN_GROUP_ORDER: readonly RunGroupID[] = ["active", "failed", "done"] as const;

export const RUN_GROUP_STATUS: Record<RunGroupID, string> = {
  active: "queued,claimed,running",
  failed: "failed,partial,evicted,interrupted",
  done: "succeeded,canceled",
};

const RUNS_EXPANDED_STORAGE_KEY = "morning-runs-expanded";

export function readExpandedRunGroups(): Record<RunGroupID, boolean> {
  const defaults: Record<RunGroupID, boolean> = {
    active: true,
    failed: true,
    done: false,
  };
  try {
    const raw = window.sessionStorage.getItem(RUNS_EXPANDED_STORAGE_KEY);
    if (!raw) return defaults;
    const parsed = JSON.parse(raw) as Partial<Record<RunGroupID, boolean>>;
    return {
      active: typeof parsed.active === "boolean" ? parsed.active : defaults.active,
      failed: typeof parsed.failed === "boolean" ? parsed.failed : defaults.failed,
      done: typeof parsed.done === "boolean" ? parsed.done : defaults.done,
    };
  } catch {
    return defaults;
  }
}

export function writeExpandedRunGroups(next: Record<RunGroupID, boolean>) {
  try {
    window.sessionStorage.setItem(RUNS_EXPANDED_STORAGE_KEY, JSON.stringify(next));
  } catch {
  }
}

export function markRunGroupExpanded(group: RunGroupID) {
  const current = readExpandedRunGroups();
  if (!current[group]) {
    writeExpandedRunGroups({ ...current, [group]: true });
  }
}

export function resolveRunsStatusFilter(status?: string): RunsStatusFilter {
  const value = status?.trim() ?? "";
  if (!value) return "all";
  if (value === "active" || value === RUN_GROUP_STATUS.active || value.includes("running") || value.includes("queued") || value.includes("claimed")) {
    return "active";
  }
  if (value === "failed" || value === RUN_GROUP_STATUS.failed || value.includes("failed") || value.includes("interrupted") || value.includes("evicted") || value.includes("partial")) {
    return "failed";
  }
  if (value === "done" || value === RUN_GROUP_STATUS.done || value.includes("succeeded") || value.includes("canceled")) {
    return "done";
  }
  return "all";
}

export function resolveRunGroupForStatus(status?: string): RunGroupID {
  if (status === "queued" || status === "claimed" || status === "running" || status === "pending" || status === "scheduled") {
    return "active";
  }
  if (status === "failed" || status === "partial" || status === "evicted" || status === "interrupted") {
    return "failed";
  }
  return "done";
}

export const runKeys = {
  all: () => ["runs"] as const,
  list: (query: Record<string, unknown>) => ["runs", query] as const,
  group: (
    group: RunGroupID,
    filters: Record<string, unknown>,
    purpose: "count" | "list",
    hideQuiet?: boolean,
  ) => ["runs", "group", group, filters, purpose, Boolean(hideQuiet)] as const,
  byAutomation: (automationID: string) => ["runs", "automation", automationID] as const,
  detailPrefix: () => ["run"] as const,
  detail: (runID: string | undefined) => ["run", runID] as const,
  tracePrefix: () => ["run-trace"] as const,
  trace: (runID: string | undefined) => ["run-trace", runID] as const,
  steps: (runID: string, afterCursor?: string) => ["run-steps", runID, afterCursor] as const,
  step: (stepID: string | undefined, page: number) => ["step", stepID, page] as const,
};

/** isActiveStatus marks non-terminal states that merit polling. */
export function isActiveStatus(status?: string): boolean {
  return status === "running" || status === "pending" || status === "queued" || status === "claimed" || status === "scheduled";
}

/** stageLabel names known workflow stages; unknown stages are shown verbatim. */
export function stageLabel(stage?: string): string {
  const labels: Record<string, string> = {
    resolving_sources: runsText.verifySource,
    reading: runsText.readMessages,
    reading_backup: runsText.readBackup,
    partitioning: runsText.processSegments,
    history: runsText.analyzeHistory,
    processing: runsText.working,
    completed: runsText.completed,
  };
  if (!stage) return "";
  if (stage.startsWith("report_merge")) return runsText.compactReport;
  return labels[stage] ?? stage;
}

/** originLabels names Run.originKind values; unknown kinds are shown verbatim by originLabel. */
export const originLabels: Record<string, string> = {
  get api() { return runsText.apiOrigin; },
  get chat() { return runsText.assistant; },
  get schedule() { return runsText.scheduled; },
  get message() { return runsText.message; },
  get event() { return runsText.event; },
};

/** originLabel is the Chinese label for a Run origin kind, shared by the list and detail pages. */
export function originLabel(kind?: string): string {
  if (!kind) return "";
  return originLabels[kind] ?? kind;
}

export function functionLabel(qualified: string, packageName?: string, title?: string) {
  if (title?.trim()) return title;
  if (!packageName) {
    const parts = qualified.split(".");
    if (parts.length !== 2) return qualified;
    packageName = parts[0];
  }
  const local = qualified.startsWith(`${packageName}.`) ? qualified.slice(packageName.length + 1) : qualified;
  return packageName && local ? shared.pluginFunction(packageName, local) : local;
}

export function runTitle(run: Pick<Run, "automationID" | "originKind"> & { title?: string }, snapshot?: RunDetail["config"]) {
  const persisted = run.title?.trim();
  if (persisted) return persisted;
  const config = object(snapshot);
  const plugin = object(config.plugin);
  const title = object(plugin.function).title;
  const name = typeof config.name === "string" ? config.name.trim() : "";
  return (run.automationID && name) || (run.originKind === "chat" && shared.assistantRun) ||
    functionLabel(typeof plugin.name === "string" ? plugin.name : "", typeof plugin.package === "string" ? plugin.package : undefined, typeof title === "string" ? title : undefined) ||
    name || (run.automationID ? shared.resources.automations : shared.run);
}

/** displayRunTitle renders a human-readable Run title directly from RunResp without any per-row detail fetch. */
export function displayRunTitle(run: Pick<Run, "title" | "automationID" | "originKind">): string {
  const persisted = run.title?.trim();
  if (persisted) return persisted;
  if (run.originKind === "chat") return shared.assistantRun;
  if (run.automationID) return shared.resources.automations;
  return shared.run;
}

export const RUN_LIVE_COALESCE_MS = 1200;
const MAX_SEEN_RUN_VERSIONS = 500;

function extractRunEventIdentity(event: CloudEvent): { runID: string; version: string } {
  const data = object(event.data);
  const dataRunID = typeof data.runID === "string" ? data.runID.trim() : "";
  const sourceRunID = event.source.startsWith("/runs/") ? event.source.slice("/runs/".length).trim() : "";
  const runID = dataRunID || sourceRunID;
  const status = typeof data.status === "string" ? data.status.trim() : "";
  const finishedAt = typeof data.finishedAt === "string" ? data.finishedAt.trim() : "";
  const version = status ? `${status}:${finishedAt}` : (event.id || "");
  return { runID, version };
}

function extractProducedEffectEvent(event: CloudEvent): { runID: string; dedupKey: string } {
  const data = object(event.data);
  const explicitRunID = typeof data.runID === "string" ? data.runID.trim() : "";
  const authorRunID =
    data.authorKind === "run" && typeof data.authorID === "string" ? data.authorID.trim() : "";
  const runID = explicitRunID || authorRunID;
  const entityID =
    (typeof data.actionID === "string" && data.actionID.trim()) ||
    (typeof data.outboxID === "string" && data.outboxID.trim()) ||
    event.source ||
    "";
  const status =
    (typeof data.state === "string" && data.state.trim()) ||
    (typeof data.status === "string" && data.status.trim()) ||
    "";
  const revision = typeof data.revision === "number" ? String(data.revision) : "";
  const version =
    event.type === "outbox.updated"
      ? (event.id || (revision ? `${revision}:${status}` : status))
      : (revision || status || event.id || "");
  const dedupKey = entityID && version ? `${event.type}:${entityID}:${version}` : "";
  return { runID, dedupKey };
}

/**
 * Keep completion updates and produced-attention status updates alive across page/dialog switches.
 * Uses per-query-key 1200ms coalescing and version deduplication (S-7) so bursty completions or
 * approvals never cause request storms and terminal Runs converge with updated producedAttention counts/links.
 */
export function useRunEvents(windowMs = RUN_LIVE_COALESCE_MS) {
  const queryClient = useQueryClient();
  const refresherRef = useRef<CoalescedLiveRefresher | null>(null);
  const seenVersionsRef = useRef<Map<string, string>>(new Map());
  const seenEffectsRef = useRef<Set<string>>(new Set());

  useEffect(() => {
    const { refresher, release } = acquireSharedLiveRefresher(queryClient, windowMs);
    refresherRef.current = refresher;
    return () => {
      release();
      if (refresherRef.current === refresher) {
        refresherRef.current = null;
      }
    };
  }, [queryClient, windowMs]);

  const scheduleResync = () => {
    const refresher = refresherRef.current;
    if (!refresher) return;
    refresher.scheduleMatching({ queryKey: runKeys.detailPrefix(), type: "active" });
    refresher.scheduleMatching({ queryKey: runKeys.tracePrefix(), type: "active" });
    refresher.scheduleMatching({ queryKey: runKeys.all(), type: "active" });
  };

  useEvents((event) => {
    const refresher = refresherRef.current;
    if (!refresher) return;

    if (event.type === "run.finished") {
      const { runID, version } = extractRunEventIdentity(event);
      if (runID && version) {
        const seen = seenVersionsRef.current;
        if (seen.get(runID) === version) {
          return;
        }
        if (seen.size >= MAX_SEEN_RUN_VERSIONS) {
          const oldestKey = seen.keys().next().value;
          if (oldestKey !== undefined) seen.delete(oldestKey);
        }
        seen.set(runID, version);
      }

      if (runID) {
        refresher.scheduleMatching({ queryKey: runKeys.detail(runID), exact: true });
        refresher.scheduleMatching({ queryKey: runKeys.trace(runID), exact: true });
      } else {
        refresher.scheduleMatching({ queryKey: runKeys.detailPrefix(), type: "active" });
        refresher.scheduleMatching({ queryKey: runKeys.tracePrefix(), type: "active" });
      }
      refresher.scheduleMatching({ queryKey: runKeys.all(), type: "active" });
      return;
    }

    if (event.type === "pending_action.updated" || event.type.startsWith("outbox.")) {
      const { runID, dedupKey } = extractProducedEffectEvent(event);
      if (dedupKey) {
        const seen = seenEffectsRef.current;
        if (seen.has(dedupKey)) return;
        if (seen.size >= MAX_SEEN_RUN_VERSIONS) {
          const oldest = seen.values().next().value;
          if (oldest !== undefined) seen.delete(oldest);
        }
        seen.add(dedupKey);
      }
      if (runID) {
        refresher.scheduleMatching({ queryKey: runKeys.detail(runID), exact: true });
      } else if (event.type.startsWith("outbox.")) {
        refresher.scheduleMatching({ queryKey: runKeys.detailPrefix(), type: "active" });
      }
      refresher.scheduleMatching({ queryKey: runKeys.all(), type: "active" });
    }
  }, scheduleResync);
}

export type RunsWorkbenchView = "reports" | "all";

/** resolveRunsWorkbenchView normalizes legacy view=bots links to "all" while keeping "reports". */
export function resolveRunsWorkbenchView(raw?: string): RunsWorkbenchView {
  return raw === "reports" ? "reports" : "all";
}

export type RunsGroupFilters = {
  view?: RunsWorkbenchView;
  botID?: string;
  botOnly?: boolean;
  q?: string;
  automationID?: string;
  originKind?: string;
  source?: "automation" | "chat" | "direct";
};

/**
 * useRunGroup queries one anti-starvation Run status group independently (SPEC §4.3).
 * - active: queued,claimed,running → queued[] + runs[], count = queuedTotal + runsTotal
 * - failed: failed,partial,evicted,interrupted → runs[] + unrecordedTerminals[], count = runsTotal + unrecordedTerminalsTotal
 * - done: succeeded,canceled → runs[] + unrecordedTerminals[], count = runsTotal + unrecordedTerminalsTotal;
 *   collapsed sends limit=1&hideQuiet=false, expanded defaults hideQuiet=true.
 */
export function useRunGroup(
  group: RunGroupID,
  filters: RunsGroupFilters,
  options: {
    expanded: boolean;
    hideQuiet?: boolean;
    enabled?: boolean;
    limit?: number;
  },
) {
  const purpose: "count" | "list" = options.expanded ? "list" : "count";
  const pageLimit = purpose === "count" ? 1 : (options.limit ?? 50);
  const effectiveHideQuiet =
    group === "done"
      ? purpose === "count"
        ? false
        : (options.hideQuiet ?? true)
      : undefined;

  const baseFilters = compact({
    view: filters.view,
    botID: filters.botID,
    botOnly: filters.botOnly ? true : undefined,
    q: filters.q?.trim() || undefined,
    automationID: filters.automationID,
    originKind: filters.originKind,
    source: filters.source,
  });

  const query = useInfiniteQuery({
    queryKey: runKeys.group(group, baseFilters, purpose, effectiveHideQuiet),
    enabled: options.enabled ?? true,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap<RunsResp>(
        client.GET("/api/v1/runs", {
          params: {
            query: {
              ...baseFilters,
              status: RUN_GROUP_STATUS[group],
              ...(group === "done" ? { hideQuiet: effectiveHideQuiet } : {}),
              ...(pageParam ? { cursor: pageParam } : {}),
              limit: pageLimit,
            },
          },
        }),
      ),
    getNextPageParam: (last) => {
      if (purpose === "count") return undefined;
      return last.nextCursor || (last.pagination?.has_more_before ? last.pagination.before_cursor : undefined) || undefined;
    },
    refetchInterval: (q) => {
      if (group !== "active") return false;
      const pages = q.state.data?.pages ?? [];
      const hasActive = pages.some((page) => {
        const queued = page.queued ?? [];
        const runs = page.runs ?? page.items ?? [];
        return (
          queued.length > 0 ||
          (page.queuedTotal ?? 0) > 0 ||
          (page.runsTotal ?? 0) > 0 ||
          runs.some((run) => isActiveStatus(run.status))
        );
      });
      return hasActive ? 4000 : false;
    },
  });

  const segments = useMemo(() => {
    const pages = query.data?.pages ?? [];
    const firstPage = pages[0];
    const seenMain = new Set<string>();
    const runs: Run[] = [];
    for (const page of pages) {
      const pageRuns = Array.isArray(page.runs) ? page.runs : (page.items ?? []);
      for (const r of pageRuns) {
        if (!seenMain.has(r.id)) {
          seenMain.add(r.id);
          runs.push(r);
        }
      }
    }

    const seenQueued = new Set<string>();
    const queued: Run[] = [];
    let removedFromQueued = 0;
    for (const qItem of firstPage?.queued ?? []) {
      if (seenMain.has(qItem.id)) {
        removedFromQueued += 1;
        continue;
      }
      if (!seenQueued.has(qItem.id)) {
        seenQueued.add(qItem.id);
        queued.push(qItem);
      }
    }

    const seenUnrecorded = new Set<string>();
    const unrecordedTerminals: Run[] = [];
    let removedFromUnrecorded = 0;
    for (const uItem of firstPage?.unrecordedTerminals ?? []) {
      if (seenMain.has(uItem.id) || seenQueued.has(uItem.id)) {
        removedFromUnrecorded += 1;
        continue;
      }
      if (!seenUnrecorded.has(uItem.id)) {
        seenUnrecorded.add(uItem.id);
        unrecordedTerminals.push(uItem);
      }
    }

    const runsTotal =
      typeof firstPage?.runsTotal === "number"
        ? Math.max(runs.length, firstPage.runsTotal)
        : runs.length;
    const queuedTotal =
      typeof firstPage?.queuedTotal === "number"
        ? Math.max(queued.length, firstPage.queuedTotal - removedFromQueued)
        : queued.length;
    const unrecordedTerminalsTotal =
      typeof firstPage?.unrecordedTerminalsTotal === "number"
        ? Math.max(unrecordedTerminals.length, firstPage.unrecordedTerminalsTotal - removedFromUnrecorded)
        : unrecordedTerminals.length;

    const items: Run[] =
      group === "active"
        ? [...queued, ...runs]
        : [...runs, ...unrecordedTerminals];
    const total =
      group === "active"
        ? queuedTotal + runsTotal
        : runsTotal + unrecordedTerminalsTotal;

    const unrecordedIDs = new Set(unrecordedTerminals.map((u) => u.id));
    const queuedIDs = new Set(queued.map((qItem) => qItem.id));

    return {
      queued,
      queuedTotal,
      runs,
      runsTotal,
      unrecordedTerminals,
      unrecordedTerminalsTotal,
      items: purpose === "count" ? [] : items,
      total,
      unrecordedIDs,
      queuedIDs,
    };
  }, [group, purpose, query.data]);

  return {
    ...query,
    group,
    purpose,
    ...segments,
    retry: () => retryPage(query),
  };
}

export function useRunsWorkbenchGroups(
  filters: RunsGroupFilters,
  options: {
    doneExpanded: boolean;
    doneHideQuiet: boolean;
    enabled?: boolean;
  },
) {
  const active = useRunGroup("active", filters, { expanded: true, enabled: options.enabled });
  const failed = useRunGroup("failed", filters, { expanded: true, enabled: options.enabled });
  const done = useRunGroup("done", filters, {
    expanded: options.doneExpanded,
    hideQuiet: options.doneHideQuiet,
    enabled: options.enabled,
  });

  return {
    groups: { active, failed, done },
    counts: {
      active: active.total,
      failed: failed.total,
      done: done.total,
      all: active.total + failed.total + done.total,
    },
    isInitialPending: active.isPending && failed.isPending && done.isPending,
  };
}

export function readRunDetail(runID: string) {
  return unwrapWorkspace<RunDetail & { resultSource?: string }>(client.GET("/api/v1/runs/{runID}", { ...rawResponse, params: { path: { runID } } }), source => {
    const envelope = parseWithFieldSource(source, ["data", "result"]) as { data: Omit<RunDetail, "result"> & { result?: Sourced<RunDetail["result"]> } };
    const result = envelope.data.result;
    return { ...envelope, data: { ...envelope.data, result: result?.value, resultSource: result?.source } };
  });
}

export function runDetailQuery(runID: string) {
  return queryOptions({ queryKey: runKeys.detail(runID), queryFn: () => readRunDetail(runID) });
}

/** useLiveNow ticks once per second only while active is true, cleaning up on unmount or completion. */
export function useLiveNow(active: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    setNow(Date.now());
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [active]);
  return now;
}

export const RUN_DETAIL_POLL_MS = 2000;
export const RUN_TRACE_FALLBACK_POLL_MS = 15_000;

/**
 * runDetailTraceFingerprint summarizes the lightweight RunDetail fields whose changes indicate
 * new trace steps, progress, usage, produced attention, artifacts, or terminal state transitions.
 */
export function runDetailTraceFingerprint(detail?: RunDetail): string {
  if (!detail) return "";
  const steps = (detail.steps ?? [])
    .map((step) => {
      const sessions = (step.agentSessions ?? [])
        .map((session) => `${session.sessionID ?? ""}:${session.inputEntryID ?? ""}:${session.status ?? ""}`)
        .join(",");
      return `${step.id}:${step.status}:${step.finishedAt ?? ""}:${step.error}:${sessions}`;
    })
    .join("|");
  const attention = (detail.producedAttention ?? [])
    .map((item) => `${item.kind}:${item.id}:${item.status}:${item.bucket ?? ""}`)
    .join("|");
  const usage = detail.usage
    ? [
        detail.usage.input ?? 0,
        detail.usage.output ?? 0,
        detail.usage.total ?? 0,
        detail.usage.reasoning ?? 0,
        detail.usage.cacheRead ?? 0,
        detail.usage.cacheWrite ?? 0,
      ].join(":")
    : "";
  return JSON.stringify([
    detail.id,
    detail.status,
    detail.stage,
    detail.completedSteps,
    detail.totalSteps,
    detail.finishedAt ?? "",
    detail.error,
    detail.summary ?? "",
    detail.insertedRows ?? "",
    detail.hasPrimaryReport ?? "",
    detail.scriptReceiptID ?? "",
    detail.agentLoopSessionID ?? "",
    detail.stepsPagination?.has_more_after ?? false,
    detail.stepsPagination?.after_cursor ?? "",
    usage,
    steps,
    attention,
  ]);
}

export function useRunDetail(runID: string) {
  return useQuery({
    ...runDetailQuery(runID),
    refetchInterval: (q) => (isActiveStatus(q.state.data?.status) ? RUN_DETAIL_POLL_MS : false),
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: (q) => (isActiveStatus(q.state.data?.status) ? "always" : false),
  });
}

export function runTraceQuery(runID: string) {
  return queryOptions({
    queryKey: runKeys.trace(runID),
    queryFn: () => unwrap<RunTrace>(client.GET("/api/v1/runs/{runID}/trace", { params: { path: { runID } } })),
  });
}

export type UseRunTraceOptions = {
  /** Whether the owning Run is currently active; used when no RunDetail summary drives refresh. */
  active?: boolean;
  /** Lightweight RunDetail snapshot whose fingerprint changes trigger an immediate trace refresh. */
  detail?: RunDetail;
  /** Disables blind interval polling so trace refreshes follow RunDetail summary changes. */
  summaryDriven?: boolean;
};

export function useRunTrace(runID: string, activeOrOptions: boolean | UseRunTraceOptions = false) {
  const queryClient = useQueryClient();
  const options: UseRunTraceOptions = typeof activeOrOptions === "boolean" ? { active: activeOrOptions } : activeOrOptions;
  const active = Boolean(options.active);
  const summaryDriven = options.summaryDriven ?? ("detail" in options);
  const matchingDetail = options.detail && (!options.detail.id || options.detail.id === runID) ? options.detail : undefined;
  const detailStatus = matchingDetail?.status;
  const fingerprint = runDetailTraceFingerprint(matchingDetail);

  const query = useQuery({
    ...runTraceQuery(runID),
    refetchInterval: (q) =>
      !summaryDriven && (active || isActiveStatus(q.state.data?.run?.status)) ? RUN_TRACE_FALLBACK_POLL_MS : false,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: (q) =>
      !summaryDriven && (active || isActiveStatus(q.state.data?.run?.status)) ? "always" : false,
  });

  const traceStatus = query.data?.run?.status;
  const lastFingerprintRef = useRef<{ runID: string; fingerprint: string; terminalSyncedFor: string }>({
    runID,
    fingerprint: "",
    terminalSyncedFor: "",
  });

  useEffect(() => {
    const prev = lastFingerprintRef.current;
    const needsTerminalSync = Boolean(
      fingerprint &&
      detailStatus &&
      !isActiveStatus(detailStatus) &&
      isActiveStatus(traceStatus) &&
      prev.terminalSyncedFor !== fingerprint,
    );
    if (prev.runID !== runID || !prev.fingerprint) {
      lastFingerprintRef.current = {
        runID,
        fingerprint,
        terminalSyncedFor: needsTerminalSync ? fingerprint : "",
      };
      if (needsTerminalSync) {
        void queryClient.invalidateQueries({ queryKey: runKeys.trace(runID), exact: true });
      }
      return;
    }
    if (!fingerprint) return;
    if (prev.fingerprint !== fingerprint) {
      lastFingerprintRef.current = {
        runID,
        fingerprint,
        terminalSyncedFor: needsTerminalSync ? fingerprint : "",
      };
      void queryClient.invalidateQueries({ queryKey: runKeys.trace(runID), exact: true });
      return;
    }
    if (needsTerminalSync) {
      lastFingerprintRef.current = {
        runID,
        fingerprint,
        terminalSyncedFor: fingerprint,
      };
      void queryClient.invalidateQueries({ queryKey: runKeys.trace(runID), exact: true });
    }
  }, [detailStatus, fingerprint, queryClient, runID, traceStatus]);

  return query;
}

/** buildRetryGapsPrompt formats failed analysis gaps into an explicit retry instruction for analyze.map. */
export function buildRetryGapsPrompt(gaps: RunGap[]): string {
  const lines = gaps.map((gap, index) => {
    const parts = [`${index + 1}.`];
    if (gap.channelID || gap.sessionID) {
      parts.push(`session=${[gap.channelID, gap.sessionID].filter(Boolean).join("/")}`);
    }
    parts.push(`start=${gap.start}`, `end=${gap.end}`);
    if (gap.startMsgID) parts.push(`startMsgID=${gap.startMsgID}`);
    if (gap.endMsgID) parts.push(`endMsgID=${gap.endMsgID}`);
    if (gap.error) parts.push(`error=${gap.error}`);
    return parts.join(" ");
  });
  return [
    "Retry only the failed analysis windows below using analyze.map with the exact start/end/startMsgID/endMsgID bounds, upsert the recovered results into the target table, and refresh the summary report:",
    ...lines,
  ].join("\n");
}

/** useContinueRun admits a same-session continuation Run via POST /api/v1/runs/{runID}/continue. */
export function useContinueRun(runID: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: { prompt: string; model?: string; maxSteps?: number }) =>
      unwrap<Run>(
        client.POST("/api/v1/runs/{runID}/continue", {
          params: { path: { runID } },
          body,
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: runKeys.all() });
    },
  });
}
