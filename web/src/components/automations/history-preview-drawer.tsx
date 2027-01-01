import { useMutation } from "@tanstack/react-query";
import { ChevronRight, History, Info, RotateCw, X } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useWorkbenchOverlayHost } from "@/components/automations/automation-shell";
import { SegmentedControl } from "@/components/automations/guided-form";
import { FILTER_BADGE_CLASS } from "@/components/automations/message-filter-utils";
import { Button } from "@/components/ui/button";
import { EmptyState, Skeleton } from "@/components/ui/display";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

export type PreviewHistoryReq = Schemas["http.PreviewAutomationHistoryReq"];
export type PreviewHistoryResp = Schemas["http.PreviewAutomationHistoryResp"];
export type PreviewHistorySample = Schemas["http.PreviewAutomationHistorySampleResp"];

type LookbackWindow = "24" | "168";
type PreviewTab = "sessions" | "samples";
type SampleKind = "added" | "removed" | "overlapped";

const SCAN_LIMIT = 500;
const NEUTRAL_PILL =
  "inline-flex h-5 shrink-0 items-center rounded-pill bg-muted px-2 text-[11.5px] font-medium whitespace-nowrap text-muted-foreground shadow-[inset_0_0_0_1px_var(--border)]";
const SESSION_COLS =
  "grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 docked:grid-cols-[minmax(0,1fr)_76px_44px_44px]";

function formatRangeTimestamp(iso: string | undefined, zh: boolean): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  if (zh) {
    return `${d.getMonth() + 1}月${d.getDate()}日 ${hh}:${mm}`;
  }
  const month = d.toLocaleString("en-US", { month: "short" });
  return `${month} ${d.getDate()}, ${hh}:${mm}`;
}

function formatShortSampleTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function formatFullSampleTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export interface HistoryPreviewDrawerProps {
  open: boolean;
  ruleName: string;
  botName?: string;
  isEdit: boolean;
  /** Serialized signature of current draft matching criteria to detect edits while open. */
  draftSignature: string;
  /** Validates current form criteria and builds request body; returns null if blocked (e.g. empty OR group). */
  buildRequest: (lookbackHours: number) => PreviewHistoryReq | null;
  onClose: () => void;
  returnFocusRef?: { current: HTMLButtonElement | null };
}

export function HistoryPreviewDrawer({
  open,
  ruleName,
  botName,
  isEdit,
  draftSignature,
  buildRequest,
  onClose,
  returnFocusRef,
}: HistoryPreviewDrawerProps) {
  const locale = useLocale();
  const zh = locale === "zh-Hans";
  const overlayHost = useWorkbenchOverlayHost();
  const [lookback, setLookback] = useState<LookbackWindow>("168");
  const [tab, setTab] = useState<PreviewTab>("sessions");
  const [sampleKind, setSampleKind] = useState<SampleKind>("added");
  const [openSampleKey, setOpenSampleKey] = useState("");
  const [result, setResult] = useState<PreviewHistoryResp | null>(null);
  const [errorText, setErrorText] = useState<string | null>(null);
  const [scannedSignature, setScannedSignature] = useState<string | null>(null);
  const [scannedLookback, setScannedLookback] = useState<LookbackWindow | null>(null);

  const reqSeqRef = useRef(0);
  const openRef = useRef(open);
  openRef.current = open;
  const wasOpenRef = useRef(false);

  const previewMutation = useMutation({
    mutationFn: async ({
      body,
      seq,
    }: {
      body: PreviewHistoryReq;
      seq: number;
      sig: string;
      windowHours: LookbackWindow;
    }) => {
      const resp = await unwrap<PreviewHistoryResp>(
        client.POST("/api/v1/automations/preview-history", { body }),
      );
      return { resp, seq };
    },
    onSuccess: ({ resp, seq }, vars) => {
      if (!openRef.current || seq !== reqSeqRef.current) return;
      setResult(resp);
      setErrorText(null);
      setScannedSignature(vars.sig);
      setScannedLookback(vars.windowHours);
      setOpenSampleKey("");
    },
    onError: (err, vars) => {
      if (!openRef.current || vars.seq !== reqSeqRef.current) return;
      setErrorText(errorMessage(err));
    },
  });

  const runScan = useCallback(
    (windowHours: LookbackWindow): boolean => {
      const body = buildRequest(Number(windowHours));
      if (!body) return false;
      const seq = ++reqSeqRef.current;
      setErrorText(null);
      setOpenSampleKey("");
      previewMutation.mutate({
        body: { ...body, scanLimit: SCAN_LIMIT },
        seq,
        sig: draftSignature,
        windowHours,
      });
      return true;
    },
    [buildRequest, draftSignature, previewMutation],
  );

  useEffect(() => {
    if (open && !wasOpenRef.current) {
      setLookback("168");
      setTab("sessions");
      setSampleKind("added");
      setOpenSampleKey("");
      runScan("168");
    } else if (!open && wasOpenRef.current) {
      reqSeqRef.current += 1;
      requestAnimationFrame(() => returnFocusRef?.current?.focus());
    }
    wasOpenRef.current = open;
  }, [open, runScan, returnFocusRef]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      event.preventDefault();
      onClose();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onClose]);

  if (!open) return null;

  const isLoading = previewMutation.isPending;
  const stale = Boolean(
    result &&
      ((scannedSignature !== null && scannedSignature !== draftSignature) ||
        (scannedLookback !== null && scannedLookback !== lookback)),
  );

  const notes: string[] = [];
  if (result) {
    if (isEdit && !result.baselineEnabled) {
      notes.push(automationsText.previewHistoryNoteBaselineDisabled);
    }
    if (result.botDisabled) {
      notes.push(
        formatMessage(automationsText.previewHistoryNoteBotDisabled, {
          name: botName || automationsText.previewStandalone,
        }),
      );
    }
    if (result.hasContentFilters) {
      notes.push(automationsText.previewHistoryNoteHasContent);
    }
    if (result.directUnresolvedCount > 0) {
      notes.push(
        formatMessage(automationsText.previewHistoryNoteDirectUnresolved, {
          count: result.directUnresolvedCount,
        }),
      );
    }
  }

  const activeSamples: PreviewHistorySample[] = result
    ? sampleKind === "added"
      ? (result.samples.added ?? [])
      : sampleKind === "removed"
        ? (result.samples.removed ?? [])
        : (result.samples.overlapped ?? [])
    : [];

  const content = (
    <>
      <div
        aria-hidden="true"
        data-history-preview-backdrop=""
        onClick={onClose}
        className="absolute inset-0 z-15 bg-scrim wide:hidden"
      />
      <aside
        role="dialog"
        aria-label={automationsText.previewHistoryTitle}
        data-history-preview=""
        className="absolute inset-y-0 right-0 z-20 flex w-full flex-col border-l border-border bg-background shadow-peek docked:w-[min(var(--peek-width),100%)]"
      >
        <header className="flex h-11 shrink-0 items-center gap-2 border-b border-border-subtle pr-3 pl-5">
          <History className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
          <h2 className="text-sm font-semibold whitespace-nowrap text-foreground">
            {automationsText.previewHistoryTitle}
          </h2>
          {ruleName && (
            <span className="min-w-0 truncate text-xs text-muted-foreground">{ruleName}</span>
          )}
          <span className="flex-1" />
          <button
            type="button"
            aria-label={automationsText.previewHistoryCloseAria}
            onClick={onClose}
            className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <X className="size-4" aria-hidden="true" />
          </button>
        </header>

        <div className="@container min-h-0 flex-1 overflow-y-auto overscroll-contain p-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <SegmentedControl<LookbackWindow>
              ariaLabel={automationsText.previewHistoryWindowAria}
              value={lookback}
              onChange={(next) => {
                if (runScan(next)) {
                  setLookback(next);
                }
              }}
              options={[
                { value: "24", label: automationsText.previewHistoryWindow24h },
                { value: "168", label: automationsText.previewHistoryWindow7d },
              ]}
            />
            <Button
              type="button"
              variant="outline"
              size="sm"
              loading={isLoading}
              disabled={isLoading}
              onClick={() => runScan(lookback)}
            >
              {!isLoading && <RotateCw className="size-3.5" aria-hidden />}
              {isLoading ? automationsText.previewHistoryScanning : automationsText.previewHistoryRescan}
            </Button>
          </div>

          {isLoading ? (
            <div className="mt-5 grid gap-4" aria-busy="true" data-preview-loading="">
              <Skeleton className="h-10" />
              <Skeleton className="h-16" />
              <Skeleton className="h-40" />
            </div>
          ) : errorText ? (
            <div
              role="alert"
              data-preview-error=""
              className="mt-5 grid min-w-0 justify-items-start gap-2 rounded-card border p-4 text-sm"
            >
              <p className="font-medium text-foreground">{automationsText.previewHistoryErrTitle}</p>
              <p className="text-xs text-muted-foreground">{automationsText.previewHistoryErrDesc}</p>
              <Button type="button" variant="outline" size="sm" onClick={() => runScan(lookback)}>
                <RotateCw className="size-3.5" aria-hidden />
                {automationsText.previewHistoryErrRetry}
              </Button>
              <details className="w-full text-xs text-muted-foreground">
                <summary className="w-fit cursor-pointer">{automationsText.previewHistoryErrDetails}</summary>
                <p className="mt-1.5 font-mono text-[11px] wrap-anywhere">{errorText}</p>
              </details>
            </div>
          ) : result && result.scannedCount === 0 ? (
            <div className="mt-5" data-preview-empty="">
              <EmptyState
                icon={<History className="size-5" aria-hidden />}
                title={
                  lookback === "24"
                    ? automationsText.previewHistoryEmpty24h
                    : automationsText.previewHistoryEmpty7d
                }
                description={automationsText.previewHistoryEmptyDesc}
              />
            </div>
          ) : result ? (
            <div className="mt-5 grid grid-cols-[minmax(0,1fr)] gap-4" data-preview-ready="">
              <div className="grid gap-1">
                <p data-scan-range="" className="text-lg leading-snug font-semibold text-foreground tabular">
                  {result.oldestTime && result.newestTime
                    ? `${formatRangeTimestamp(result.oldestTime, zh)} – ${formatRangeTimestamp(result.newestTime, zh)}`
                    : ""}
                </p>
                <p className="text-xs text-muted-foreground tabular">
                  {formatMessage(
                    result.truncated
                      ? automationsText.previewHistoryRangeTruncated
                      : automationsText.previewHistoryRangeComplete,
                    { limit: SCAN_LIMIT },
                  )}
                </p>
              </div>

              {stale && (
                <p role="status" data-preview-stale="" className="text-xs text-foreground">
                  {automationsText.previewHistoryStaleNotice}
                </p>
              )}

              <dl className="grid grid-cols-6 gap-px overflow-hidden rounded-card border border-border-subtle bg-border-subtle docked:grid-cols-5">
                <div className="col-span-3 grid content-start gap-0.5 bg-card px-3 py-2.5 docked:col-span-1">
                  <dt className="text-[11px] text-muted-foreground">{automationsText.previewHistoryStatScanned}</dt>
                  <dd className="text-base font-semibold whitespace-nowrap text-foreground tabular">
                    {result.scannedCount}
                  </dd>
                </div>
                <div className="col-span-3 grid content-start gap-0.5 bg-card px-3 py-2.5 docked:col-span-1">
                  <dt className="text-[11px] text-muted-foreground">{automationsText.previewHistoryStatBeforeAfter}</dt>
                  <dd className="text-base font-semibold whitespace-nowrap text-foreground tabular">
                    {result.counts.baseline}
                    <span className="mx-1 font-normal text-muted-foreground">→</span>
                    {result.counts.proposed}
                  </dd>
                </div>
                <div className="col-span-2 grid content-start gap-0.5 bg-card px-3 py-2.5 docked:col-span-1">
                  <dt className="text-[11px] text-muted-foreground">{automationsText.previewHistoryStatAdded}</dt>
                  <dd className="text-base font-semibold whitespace-nowrap text-foreground tabular">
                    +{result.counts.added}
                  </dd>
                </div>
                <div className="col-span-2 grid content-start gap-0.5 bg-card px-3 py-2.5 docked:col-span-1">
                  <dt className="text-[11px] text-muted-foreground">{automationsText.previewHistoryStatRemoved}</dt>
                  <dd className="text-base font-semibold whitespace-nowrap text-foreground tabular">
                    −{result.counts.removed}
                  </dd>
                </div>
                <div className="col-span-2 grid content-start gap-0.5 bg-card px-3 py-2.5 docked:col-span-1">
                  <dt className="text-[11px] text-muted-foreground">{automationsText.previewHistoryStatOverlapped}</dt>
                  <dd className="text-base font-semibold whitespace-nowrap text-foreground tabular">
                    {result.counts.overlapped}
                  </dd>
                </div>
              </dl>

              {notes.length > 0 && (
                <div
                  data-preview-notes=""
                  className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-muted/40"
                >
                  {notes.map((text, idx) => (
                    <p
                      key={idx}
                      role="status"
                      className="flex items-start gap-2 px-3 py-2 text-xs leading-relaxed text-muted-foreground"
                    >
                      <Info className="mt-[3px] size-3.5 shrink-0" aria-hidden="true" />
                      <span className="min-w-0 wrap-anywhere">{text}</span>
                    </p>
                  ))}
                </div>
              )}

              <div className="grid grid-cols-[minmax(0,1fr)] gap-2">
                <div
                  role="tablist"
                  aria-label={automationsText.previewHistoryTabsAria}
                  className="flex items-center gap-4 border-b border-border-subtle"
                >
                  <button
                    type="button"
                    role="tab"
                    aria-selected={tab === "sessions"}
                    onClick={() => {
                      setTab("sessions");
                      setOpenSampleKey("");
                    }}
                    className={cn(
                      "-mb-px inline-flex h-9 items-center gap-1.5 border-b-2 text-sm transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      tab === "sessions"
                        ? "border-primary font-medium text-foreground"
                        : "border-transparent text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {automationsText.previewHistoryTabSessions}
                    <span className="text-xs font-normal text-muted-foreground tabular">
                      {result.totalAffectedSessions}
                    </span>
                  </button>
                  <button
                    type="button"
                    role="tab"
                    aria-selected={tab === "samples"}
                    onClick={() => {
                      setTab("samples");
                      setOpenSampleKey("");
                    }}
                    className={cn(
                      "-mb-px inline-flex h-9 items-center gap-1.5 border-b-2 text-sm transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      tab === "samples"
                        ? "border-primary font-medium text-foreground"
                        : "border-transparent text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {automationsText.previewHistoryTabSamples}
                  </button>
                </div>

                {tab === "sessions" ? (
                  <div data-session-changes="">
                    {result.bySession.length === 0 ? (
                      <p className="py-6 text-center text-xs text-muted-foreground">
                        {automationsText.previewHistoryNoSessionsAffected}
                      </p>
                    ) : (
                      <>
                        <div className={cn(SESSION_COLS, "hidden h-8 text-[11px] font-medium text-muted-foreground docked:grid")}>
                          <span>{automationsText.previewHistoryColSession}</span>
                          <span className="text-right">{automationsText.previewHistoryColBeforeAfter}</span>
                          <span className="text-right">{automationsText.previewHistoryColAdded}</span>
                          <span className="text-right">{automationsText.previewHistoryColRemoved}</span>
                        </div>
                        <ul className="divide-y divide-border-subtle docked:border-t docked:border-border-subtle">
                          {result.bySession.map((row) => {
                            const displayName = row.sessionName || row.sessionID;
                            const subParts = [
                              row.channelName || row.channelID,
                              ...(row.overlapped > 0
                                ? [formatMessage(automationsText.previewHistorySessionOverlap, { count: row.overlapped })]
                                : []),
                              ...(row.directUnresolved
                                ? [automationsText.previewHistorySessionNotCounted]
                                : []),
                            ];
                            const changeText = `${row.baseline} → ${row.proposed}`;
                            const deltaText =
                              [row.added ? `+${row.added}` : "", row.removed ? `−${row.removed}` : ""]
                                .filter(Boolean)
                                .join(" ") || "0";
                            const hasDelta = row.added > 0 || row.removed > 0;
                            return (
                              <li key={`${row.channelID}:${row.sessionID}`} className={cn(SESSION_COLS, "min-h-[52px] py-2")}>
                                <span className="grid min-w-0 gap-0.5">
                                  <span className="truncate text-sm font-medium text-foreground" title={displayName}>
                                    {displayName}
                                  </span>
                                  <span className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
                                    <span className="truncate">{subParts.join(" · ")}</span>
                                    {row.directUnresolved && (
                                      <span className={NEUTRAL_PILL}>
                                        {automationsText.previewHistoryUnknownTypeBadge}
                                      </span>
                                    )}
                                  </span>
                                </span>
                                <span className="grid gap-0.5 text-right tabular docked:hidden">
                                  <span className={cn("text-base", hasDelta ? "font-semibold text-foreground" : "text-muted-foreground")}>
                                    {deltaText}
                                  </span>
                                  <span className="text-xs text-muted-foreground">{changeText}</span>
                                </span>
                                <span className="hidden text-right text-xs text-muted-foreground tabular docked:block">
                                  {changeText}
                                </span>
                                <span
                                  className={cn(
                                    "hidden text-right text-base tabular docked:block",
                                    row.added > 0 ? "font-semibold text-foreground" : "text-muted-foreground",
                                  )}
                                >
                                  {row.added > 0 ? `+${row.added}` : "0"}
                                </span>
                                <span
                                  className={cn(
                                    "hidden text-right text-base tabular docked:block",
                                    row.removed > 0 ? "font-semibold text-foreground" : "text-muted-foreground",
                                  )}
                                >
                                  {row.removed > 0 ? `−${row.removed}` : "0"}
                                </span>
                              </li>
                            );
                          })}
                        </ul>
                      </>
                    )}
                  </div>
                ) : (
                  <div data-samples="" className="grid grid-cols-[minmax(0,1fr)] gap-2 pt-1">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <SegmentedControl<SampleKind>
                        ariaLabel={automationsText.previewHistorySampleKindAria}
                        value={sampleKind}
                        onChange={(next) => {
                          setSampleKind(next);
                          setOpenSampleKey("");
                        }}
                        options={[
                          {
                            value: "added",
                            label: formatMessage(automationsText.previewHistorySampleAdded, {
                              count: result.counts.added,
                            }),
                          },
                          {
                            value: "removed",
                            label: formatMessage(automationsText.previewHistorySampleRemoved, {
                              count: result.counts.removed,
                            }),
                          },
                          {
                            value: "overlapped",
                            label: formatMessage(automationsText.previewHistorySampleOverlapped, {
                              count: result.counts.overlapped,
                            }),
                          },
                        ]}
                      />
                      <span className="text-xs text-muted-foreground">
                        {automationsText.previewHistorySampleLimitNote}
                      </span>
                    </div>

                    {activeSamples.length === 0 ? (
                      <p className="py-6 text-center text-xs text-muted-foreground">
                        {automationsText.previewHistorySampleEmpty}
                      </p>
                    ) : (
                      <ul className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card">
                        {activeSamples.map((sample) => {
                          const sampleKey = `${sampleKind}:${sample.eventID}:${sample.sequence}`;
                          const isOpen = openSampleKey === sampleKey;
                          const overlaps = sample.overlappingAutomations ?? [];
                          return (
                            <li key={sampleKey}>
                              <button
                                type="button"
                                aria-expanded={isOpen}
                                onClick={() => setOpenSampleKey(isOpen ? "" : sampleKey)}
                                className="flex min-h-[52px] w-full items-center gap-2.5 px-3 py-2 text-left transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
                              >
                                <ChevronRight
                                  aria-hidden="true"
                                  className={cn(
                                    "size-3.5 shrink-0 text-muted-foreground transition-transform duration-150",
                                    isOpen && "rotate-90",
                                  )}
                                />
                                <span className="grid min-w-0 flex-1 gap-0.5">
                                  <span className="truncate text-sm font-medium text-foreground">
                                    {sample.sessionName || sample.sessionID}
                                  </span>
                                  <span className="truncate text-xs text-muted-foreground">
                                    {sample.senderName || sample.senderID}
                                  </span>
                                </span>
                                {sample.isMentionSelf && (
                                  <span className={NEUTRAL_PILL}>
                                    {automationsText.previewHistorySampleMentioned}
                                  </span>
                                )}
                                {overlaps.length > 0 && (
                                  <span className={NEUTRAL_PILL}>
                                    {formatMessage(automationsText.previewHistorySampleOverlapBadge, {
                                      count: overlaps.length,
                                    })}
                                  </span>
                                )}
                                <span className="shrink-0 text-xs text-muted-foreground tabular">
                                  {formatShortSampleTime(sample.time)}
                                </span>
                              </button>
                              {isOpen && (
                                <div
                                  data-sample-detail=""
                                  className="border-t border-border-subtle bg-muted/40 py-3 pr-3 pl-9"
                                >
                                  <dl className="grid grid-cols-[72px_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-xs">
                                    <dt className="text-muted-foreground">{automationsText.previewHistoryFactTime}</dt>
                                    <dd className="min-w-0 wrap-anywhere text-foreground tabular">
                                      {formatFullSampleTime(sample.time)}
                                    </dd>
                                    <dt className="text-muted-foreground">{automationsText.previewHistoryFactEventID}</dt>
                                    <dd className="min-w-0 wrap-anywhere font-mono text-foreground">{sample.eventID}</dd>
                                    <dt className="text-muted-foreground">{automationsText.previewHistoryFactMessageID}</dt>
                                    <dd className="min-w-0 wrap-anywhere font-mono text-foreground">{sample.messageID}</dd>
                                    <dt className="text-muted-foreground">{automationsText.previewHistoryFactChannel}</dt>
                                    <dd className="min-w-0 wrap-anywhere text-foreground">
                                      {sample.channelName || sample.channelID}
                                    </dd>
                                    <dt className="text-muted-foreground">{automationsText.previewHistoryFactSessionID}</dt>
                                    <dd className="min-w-0 wrap-anywhere font-mono text-foreground">{sample.sessionID}</dd>
                                    <dt className="text-muted-foreground">{automationsText.previewHistoryFactSenderID}</dt>
                                    <dd className="min-w-0 wrap-anywhere font-mono text-foreground">{sample.senderID}</dd>
                                    <dt className="text-muted-foreground">{automationsText.previewHistoryFactMentionSelf}</dt>
                                    <dd className="min-w-0 wrap-anywhere text-foreground">
                                      {sample.isMentionSelf
                                        ? automationsText.previewHistoryFactYes
                                        : automationsText.previewHistoryFactNo}
                                    </dd>
                                    {overlaps.length > 0 && (
                                      <>
                                        <dt className="leading-5 text-muted-foreground">
                                          {automationsText.previewHistoryFactOverlapRules}
                                        </dt>
                                        <dd className="flex min-w-0 flex-wrap gap-1.5">
                                          {overlaps.map((o) => (
                                            <span key={o.id} className={FILTER_BADGE_CLASS}>
                                              <span className="truncate">{o.name || o.id}</span>
                                            </span>
                                          ))}
                                        </dd>
                                      </>
                                    )}
                                  </dl>
                                  <p className="mt-2.5 text-xs text-muted-foreground">
                                    {automationsText.previewHistoryNoBodyNote}
                                  </p>
                                </div>
                              )}
                            </li>
                          );
                        })}
                      </ul>
                    )}
                  </div>
                )}
              </div>
            </div>
          ) : null}
        </div>
      </aside>
    </>
  );

  return overlayHost ? createPortal(content, overlayHost) : content;
}
