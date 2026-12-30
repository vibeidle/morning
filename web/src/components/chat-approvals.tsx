import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Clock,
  Loader2,
  RotateCw,
  Shield,
  ShieldCheck,
  ShieldMinus,
  ShieldX,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState, type KeyboardEvent } from "react";
import { PluginScanFindingsList, type PluginScanFindingItem, type PluginScanFindingLocation } from "@/components/plugins/scan-findings";
import { Button } from "@/components/ui/button";
import { LoadError } from "@/components/ui/display";
import { Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { attentionKeys, generateApprovalRequestID } from "@/lib/attention";
import { chatKeys, shouldFocusDock } from "@/lib/chat-session";
import { useEvents } from "@/lib/events";
import { cn, formatDateTime } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

export type ChatApprovalCardData = Schemas["http.ChatApprovalResp"];

/** isApprovalActive reports whether an approval card belongs in the bottom Dock rather than settled in-stream. */
export function isApprovalActive(card: ChatApprovalCardData): boolean {
  return (
    card.status === "pending" ||
    card.status === "dispatching" ||
    (card.status === "answered" && Boolean(card.canResume) && Boolean(card.resumeError))
  );
}

function formatArgsPreview(args: Record<string, unknown> | undefined): string {
  if (!args || Object.keys(args).length === 0) return "{}";
  try {
    return JSON.stringify(args, null, 2);
  } catch {
    return "{}";
  }
}

type ApprovalCapabilityItem = {
  label: string;
  detail: string;
};

function summarizeCapabilityObject(raw: Record<string, unknown>): string[] {
  const parts: string[] = [];
  if (typeof raw.execution === "string" && raw.execution) parts.push(raw.execution);
  if (typeof raw.visibility === "string" && raw.visibility) parts.push(`visibility:${raw.visibility}`);
  if (raw.exec === true) parts.push("exec");
  for (const key of ["hooks", "skills", "replaces", "domains"] as const) {
    const val = raw[key];
    if (Array.isArray(val) && val.length > 0) {
      parts.push(`${key}: ${val.filter((item): item is string => typeof item === "string").join(", ")}`);
    }
  }
  if (Array.isArray(raw.functions) && raw.functions.length > 0) {
    const names = raw.functions
      .map((fn) => (fn && typeof fn === "object" && typeof (fn as Record<string, unknown>).name === "string" ? (fn as Record<string, unknown>).name as string : ""))
      .filter(Boolean);
    if (names.length > 0) parts.push(`functions: ${names.join(", ")}`);
  }
  return parts;
}

function parseApprovalCapabilities(raw: unknown): ApprovalCapabilityItem[] {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return [];
  const obj = raw as Record<string, unknown>;
  if (Array.isArray(obj.packages)) {
    return obj.packages
      .filter((pkg): pkg is Record<string, unknown> => Boolean(pkg && typeof pkg === "object" && !Array.isArray(pkg)))
      .map((pkg) => {
        const name = typeof pkg.name === "string" ? pkg.name : "plugin";
        const digest = typeof pkg.digest === "string" && pkg.digest ? ` (${pkg.digest.slice(0, 12)})` : "";
        const nested = pkg.capabilities && typeof pkg.capabilities === "object" && !Array.isArray(pkg.capabilities)
          ? summarizeCapabilityObject(pkg.capabilities as Record<string, unknown>)
          : [];
        return { label: `${name}${digest}`, detail: nested.join(" · ") };
      });
  }
  const summary = summarizeCapabilityObject(obj);
  return summary.length > 0 ? [{ label: "", detail: summary.join(" · ") }] : [];
}

function parseApprovalFindings(raw: unknown): PluginScanFindingItem[] {
  if (!Array.isArray(raw)) return [];
  const items: PluginScanFindingItem[] = [];
  for (const entry of raw) {
    if (!entry || typeof entry !== "object") continue;
    const rec = entry as Record<string, unknown>;
    const message = typeof rec.message === "string" ? rec.message : "";
    if (!message) continue;
    const locations: PluginScanFindingLocation[] = [];
    if (Array.isArray(rec.locations)) {
      for (const rawLoc of rec.locations) {
        if (!rawLoc || typeof rawLoc !== "object") continue;
        const loc = rawLoc as Record<string, unknown>;
        if (typeof loc.file !== "string" || !loc.file) continue;
        locations.push({
          file: loc.file,
          line: typeof loc.line === "number" ? loc.line : undefined,
          snippet: typeof loc.snippet === "string" ? loc.snippet : undefined,
        });
      }
    }
    items.push({
      severity: typeof rec.severity === "string" ? rec.severity : "note",
      category: typeof rec.category === "string" ? rec.category : undefined,
      file: typeof rec.file === "string" ? rec.file : undefined,
      line: typeof rec.line === "number" ? rec.line : undefined,
      snippet: typeof rec.snippet === "string" ? rec.snippet : undefined,
      message,
      count: typeof rec.count === "number" ? rec.count : undefined,
      target: typeof rec.target === "string" ? rec.target : undefined,
      locations: locations.length > 0 ? locations : undefined,
    });
  }
  return items;
}

function parseApprovalInUseLines(raw: unknown): string[] {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return [];
  const rec = raw as Record<string, unknown>;
  const countOf = (key: string): number => {
    const v = rec[key];
    return typeof v === "number" && Number.isFinite(v) && v > 0 ? Math.floor(v) : 0;
  };
  const lines: string[] = [];
  const activeAutomations = countOf("activeAutomations");
  const pinnedPages = countOf("pinnedPages");
  const acceptedMounts = countOf("acceptedMounts");
  const ownTables = countOf("ownTables");
  if (activeAutomations > 0) lines.push(formatMessage(pt("InUseAutomations"), { count: activeAutomations }));
  if (pinnedPages > 0) lines.push(formatMessage(pt("InUsePinnedPages"), { count: pinnedPages }));
  if (acceptedMounts > 0) lines.push(formatMessage(pt("InUseMounts"), { count: acceptedMounts }));
  if (ownTables > 0) lines.push(formatMessage(pt("InUseTables"), { count: ownTables }));
  return lines;
}

function hasArgs(args: Record<string, unknown> | undefined): boolean {
  return Boolean(args && Object.keys(args).length > 0);
}

function extractRejectReason(card: ChatApprovalCardData): string {
  const result = card.result as Record<string, unknown> | undefined;
  const reason = typeof result?.reason === "string" ? result.reason.trim() : "";
  if (!reason || reason === "Rejected by administrator") return "";
  return reason;
}

function formatApprovalClock(iso?: string): string {
  if (!iso) return "";
  const formatted = formatDateTime(iso);
  return formatted.split(" ")[1] ?? "";
}

export type ChatApprovalCardProps = {
  card: ChatApprovalCardData;
  onChanged: () => void;
  onCompleted?: () => void;
  dock?: boolean;
  collapsed?: boolean;
  onCollapsedChange?: (collapsed: boolean) => void;
};

/**
 * ChatApprovalCard renders one Chat 4A tool approval card with allow-once, allow-session,
 * lazy reject-with-optional-reason, dispatching status, and resume-error retry controls.
 * Strictly displays only real backend fields (redacted args default-collapsed) with full ZH/EN localization.
 */
export function ChatApprovalCard({
  card,
  onChanged,
  onCompleted,
  dock = false,
  collapsed = false,
  onCollapsedChange,
}: ChatApprovalCardProps) {
  useLocale();
  const [rejecting, setRejecting] = useState(false);
  const [rejectReason, setRejectReason] = useState("");
  const [rawOpen, setRawOpen] = useState(false);
  const [submitting, setSubmitting] = useState<"approve_once" | "approve_session" | "reject" | "resume" | null>(null);
  const [error, setError] = useState("");
  const submittingRef = useRef(false);
  const sectionRef = useRef<HTMLElement>(null);
  const rejectBtnRef = useRef<HTMLButtonElement>(null);
  const expandBtnRef = useRef<HTMLButtonElement>(null);
  const prevCollapsedRef = useRef(collapsed);
  const prevRejectingRef = useRef(rejecting);

  const editable = card.status === "pending" && Boolean(card.canDecide);
  const displayName = card.toolTitle || card.toolID;
  const capabilityItems = parseApprovalCapabilities(card.capabilities);
  const findingItems = parseApprovalFindings(card.findings);
  const inUseLines = parseApprovalInUseLines(card.inUse);

  useEffect(() => {
    const wasCollapsed = prevCollapsedRef.current;
    prevCollapsedRef.current = collapsed;
    if (!dock || (card.status !== "pending" && card.status !== "dispatching")) return;
    if (!shouldFocusDock(sectionRef.current)) return;
    if (collapsed) {
      if (!wasCollapsed) {
        expandBtnRef.current?.focus();
      }
      return;
    }
    sectionRef.current?.focus();
  }, [dock, collapsed, card.id, card.status]);

  useEffect(() => {
    const wasRejecting = prevRejectingRef.current;
    prevRejectingRef.current = rejecting;
    if (wasRejecting && !rejecting && !collapsed && shouldFocusDock(sectionRef.current)) {
      (rejectBtnRef.current ?? sectionRef.current)?.focus();
    }
  }, [rejecting, collapsed]);

  const decide = useCallback(
    async (decision: "approve_once" | "approve_session" | "reject") => {
      if (submittingRef.current) return;
      submittingRef.current = true;
      setSubmitting(decision);
      setError("");
      try {
        await unwrap(
          client.POST("/api/v1/chat/sessions/{sessionID}/approvals/{entryID}", {
            params: { path: { sessionID: card.sessionID, entryID: card.id } },
            body: {
              decision,
              requestID: generateApprovalRequestID(),
              ...(decision === "reject" && rejectReason.trim() ? { rejectReason: rejectReason.trim() } : {}),
            },
          }),
        );
        setRejecting(false);
        onChanged();
        onCompleted?.();
      } catch (e) {
        setError(errorMessage(e));
        onChanged();
      } finally {
        submittingRef.current = false;
        setSubmitting(null);
      }
    },
    [card.id, card.sessionID, onChanged, onCompleted, rejectReason],
  );

  const resume = useCallback(async () => {
    if (submittingRef.current) return;
    submittingRef.current = true;
    setSubmitting("resume");
    setError("");
    try {
      await unwrap(
        client.POST("/api/v1/chat/sessions/{sessionID}/approvals/{entryID}/resume", {
          params: { path: { sessionID: card.sessionID, entryID: card.id } },
        }),
      );
      onChanged();
      onCompleted?.();
    } catch (e) {
      setError(errorMessage(e));
      onChanged();
    } finally {
      submittingRef.current = false;
      setSubmitting(null);
    }
  }, [card.id, card.sessionID, onChanged, onCompleted]);

  if (card.status === "answered" && card.resumeError) {
    return (
      <section
        aria-label={formatMessage(assistantText.approvalAriaLabel, { name: displayName })}
        data-chat-approval-card={card.id}
        data-approval-resume-bar={card.id}
        className={cn(
          "flex flex-col gap-2 rounded-dialog border border-border bg-card p-2 pl-3.5",
          dock && "shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200",
        )}
      >
        <div className="flex min-h-[30px] items-center gap-2.5">
          <AlertTriangle className="size-[15px] shrink-0 text-destructive" aria-hidden />
          <span role="alert" title={card.resumeError} className="min-w-0 flex-1 text-[13px] leading-snug text-foreground">
            {assistantText.approvalResumeFailed}
          </span>
          {card.canResume && (
            <Button
              type="button"
              size="sm"
              disabled={submitting !== null}
              onClick={() => void resume()}
              className="h-[30px] shrink-0 gap-1.5 rounded-lg px-3 text-xs"
            >
              <RotateCw className={cn("size-3.5", submitting === "resume" && "animate-spin")} aria-hidden />
              <span>{submitting === "resume" ? assistantText.retrying : assistantText.retry}</span>
            </Button>
          )}
        </div>
        {error && (
          <p role="alert" className="text-xs text-destructive">
            {error}
          </p>
        )}
      </section>
    );
  }

  if (card.status !== "pending" && card.status !== "dispatching") {
    return (
      <section
        aria-label={formatMessage(assistantText.approvalAriaLabel, { name: displayName })}
        data-chat-approval-card={card.id}
        className="rounded-lg border bg-card px-3.5 py-2.5"
      >
        <ApprovalReceipt card={card} />
      </section>
    );
  }

  if (dock && collapsed) {
    return (
      <div
        role="region"
        aria-label={formatMessage(assistantText.approvalAriaLabel, { name: displayName })}
        data-dock-collapsed="approval"
        className="flex min-h-[46px] items-center gap-2.5 rounded-dialog border border-border bg-card py-2 pr-2 pl-3.5 shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200"
      >
        <Shield className="size-[15px] shrink-0 text-warning" aria-hidden />
        <span className="min-w-0 flex-1 truncate text-[13px] text-foreground">
          {card.status === "dispatching"
            ? `${assistantText.approvalDispatchingShort} · ${displayName}`
            : `${assistantText.waitingForApproval} · ${displayName}`}
        </span>
        <Button
          ref={expandBtnRef}
          type="button"
          size="sm"
          onClick={() => onCollapsedChange?.(false)}
          className="h-[30px] shrink-0 gap-1.5 rounded-lg px-3 text-xs"
        >
          <ChevronUp className="size-3.5" aria-hidden />
          <span>{assistantText.expand}</span>
        </Button>
      </div>
    );
  }

  function handleKeyDown(e: KeyboardEvent<HTMLElement>) {
    if (e.key === "Escape") {
      if (rejecting) {
        e.preventDefault();
        setRejecting(false);
        return;
      }
      if (dock && onCollapsedChange) {
        e.preventDefault();
        onCollapsedChange(true);
      }
      return;
    }
    if (
      dock &&
      editable &&
      !rejecting &&
      submitting === null &&
      e.key === "Enter" &&
      !e.shiftKey &&
      !e.metaKey &&
      !e.ctrlKey &&
      !e.altKey &&
      !e.nativeEvent.isComposing &&
      e.target === sectionRef.current
    ) {
      e.preventDefault();
      void decide("approve_once");
    }
  }

  return (
    <section
      ref={sectionRef}
      tabIndex={dock ? -1 : undefined}
      role={dock ? "dialog" : undefined}
      aria-label={formatMessage(assistantText.approvalAriaLabel, { name: displayName })}
      data-chat-approval-card={card.id}
      onKeyDown={handleKeyDown}
      className={cn(
        "rounded-dialog border border-border bg-card outline-none",
        dock && "shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200",
      )}
    >
      <div className="flex h-10 items-center gap-2 border-b border-border-subtle pr-2 pl-3.5">
        <Shield className="size-[15px] shrink-0 text-warning" aria-hidden />
        <span className="text-[13px] font-medium text-foreground">{assistantText.approvalNeeded}</span>
        <span className="flex-1" />
        {dock && onCollapsedChange && (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={assistantText.collapse}
            title={assistantText.collapseTip}
            onClick={() => onCollapsedChange(true)}
            className="size-7 text-muted-foreground hover:text-foreground"
          >
            <ChevronDown className="size-4" aria-hidden />
          </Button>
        )}
      </div>

      <div className="space-y-2.5 px-4 pt-3 pb-1">
        <div>
          <div className="text-sm font-medium text-foreground">{displayName}</div>
          {((card.toolID && card.toolID !== displayName) || card.op) && (
            <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              {card.toolID && card.toolID !== displayName && <code className="font-mono text-xs">{card.toolID}</code>}
              {card.toolID && card.toolID !== displayName && card.op && <span aria-hidden>·</span>}
              {card.op && <span>{card.op}</span>}
            </div>
          )}
        </div>

        {card.execWarning && (
          <div
            role="note"
            data-approval-exec-warning=""
            className="flex items-start gap-2 rounded-lg bg-warning-soft px-2.5 py-2 text-xs text-warning"
          >
            <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>{card.execWarning}</span>
          </div>
        )}

        {inUseLines.length > 0 && (
          <div
            role="note"
            data-approval-in-use=""
            className="rounded-lg border border-warning/40 bg-warning-soft px-2.5 py-2 text-xs text-foreground"
          >
            <div className="font-medium text-warning">{pt("InUseWarningTitle")}</div>
            <div className="mt-1">{inUseLines.join(" · ")}</div>
          </div>
        )}

        {capabilityItems.length > 0 && (
          <div data-approval-capabilities="" className="space-y-1 rounded-lg bg-muted/60 px-2.5 py-2 text-xs">
            <div className="font-medium text-foreground">{assistantText.approvalCapabilities}</div>
            {capabilityItems.map((item, idx) => (
              <div key={idx} className="break-words text-muted-foreground">
                {item.label && <strong className="mr-1.5 font-medium text-foreground">{item.label}</strong>}
                <span>{item.detail}</span>
              </div>
            ))}
          </div>
        )}

        {findingItems.length > 0 && (
          <div data-approval-findings="">
            <PluginScanFindingsList
              findings={findingItems}
              title={assistantText.approvalFindings}
              compact
            />
          </div>
        )}

        {editable && card.disableSessionAllow && (
          <p className="text-xs text-muted-foreground">{assistantText.approvalSessionDisabled}</p>
        )}

        <div>
          <button
            type="button"
            aria-expanded={rawOpen}
            onClick={() => setRawOpen((v) => !v)}
            className="-ml-1.5 inline-flex h-6 items-center gap-1 rounded-control px-1.5 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
          >
            <ChevronRight className={cn("size-3 shrink-0 transition-transform", rawOpen && "rotate-90")} aria-hidden />
            <span>{assistantText.parameters}</span>
          </button>
          {rawOpen && (
            <pre className="mt-1 max-h-36 overflow-auto rounded-lg bg-muted px-2.5 py-2 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all text-muted-foreground">
              {formatArgsPreview(card.args)}
            </pre>
          )}
        </div>

        {card.status === "dispatching" && (
          <div role="status" className="flex items-center gap-2 pb-2 text-[13px] text-muted-foreground">
            <Loader2 className="size-3.5 shrink-0 animate-spin text-foreground" aria-hidden />
            <span>
              {card.cancelRequested
                ? assistantText.approvalDispatchingCancelRequested
                : assistantText.approvalDispatching}
            </span>
          </div>
        )}

        {card.status === "pending" && !card.canDecide && (
          <p className="pb-2 text-xs text-muted-foreground">{assistantText.approvalOnlyOriginalAdmin}</p>
        )}

        {error && (
          <p role="alert" className="rounded-md bg-destructive-soft px-2.5 py-1.5 text-xs text-destructive">
            {error}
          </p>
        )}
      </div>

      {editable && rejecting && (
        <div className="px-4 pt-1">
          <Textarea
            aria-label={assistantText.approvalRejectReasonPlaceholder}
            placeholder={assistantText.approvalRejectReasonPlaceholder}
            rows={2}
            disabled={submitting !== null}
            value={rejectReason}
            onChange={(e) => setRejectReason(e.target.value)}
            autoFocus
            className="text-[13px]"
          />
        </div>
      )}

      {editable && (
        <div className="flex items-center gap-2 py-3 pr-3 pl-4">
          {!rejecting ? (
            <>
              <Button
                ref={rejectBtnRef}
                type="button"
                variant="ghost"
                size="sm"
                disabled={submitting !== null}
                onClick={() => setRejecting(true)}
                className="-ml-2.5 h-[30px] px-2.5 text-[13px] text-muted-foreground hover:text-foreground"
              >
                {assistantText.approvalReject}
              </Button>
              <span className="flex-1" />
              {!card.disableSessionAllow && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  loading={submitting === "approve_session"}
                  disabled={submitting !== null}
                  onClick={() => void decide("approve_session")}
                  className="h-[30px] rounded-lg px-3 text-[13px]"
                >
                  {assistantText.approvalAllowSession}
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                title={dock ? assistantText.approvalAllowOnceTip : undefined}
                loading={submitting === "approve_once"}
                disabled={submitting !== null}
                onClick={() => void decide("approve_once")}
                className="h-[30px] rounded-lg px-3.5 text-[13px]"
              >
                {assistantText.approvalAllowOnce}
              </Button>
            </>
          ) : (
            <>
              <span className="flex-1" />
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={submitting !== null}
                onClick={() => setRejecting(false)}
                className="h-[30px] px-3 text-[13px] text-muted-foreground hover:text-foreground"
              >
                {assistantText.cancel}
              </Button>
              <Button
                type="button"
                size="sm"
                loading={submitting === "reject"}
                disabled={submitting !== null}
                onClick={() => void decide("reject")}
                className="h-[30px] rounded-lg px-3.5 text-[13px]"
              >
                {assistantText.approvalConfirmReject}
              </Button>
            </>
          )}
        </div>
      )}
    </section>
  );
}

/** ApprovalReceipt renders the quiet single-line waiting anchor or settled shield record inside a TurnView. */
export function ApprovalReceipt({
  card,
  dockCollapsed = false,
  onExpandDock,
}: {
  card: ChatApprovalCardData;
  dockCollapsed?: boolean;
  onExpandDock?: () => void;
}) {
  const locale = useLocale();
  const colon = locale === "zh-Hans" ? "：" : ": ";
  const [expanded, setExpanded] = useState(false);
  const displayName = card.toolTitle || card.toolID;

  if (card.status === "pending") {
    return (
      <div
        data-approval-anchor={card.id}
        className="flex h-7 items-center gap-2 text-[13px] text-foreground"
      >
        <span
          aria-hidden
          className="size-2 shrink-0 animate-pulse rounded-full border-[1.5px] border-warning"
        />
        <span className="min-w-0 flex-1 truncate">{assistantText.waitingForApproval}</span>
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
    );
  }

  if (card.status === "dispatching") {
    return (
      <div
        data-approval-anchor={card.id}
        className="flex h-7 items-center gap-2 text-[13px] text-foreground"
      >
        <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" aria-hidden />
        <span className="min-w-0 flex-1 truncate">{assistantText.approvalDispatchingShort}</span>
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
    );
  }

  const isAnswered = card.status === "answered";
  const isRejected = isAnswered && card.decisionMode === "reject";
  const isAllowed = isAnswered && !isRejected;
  const Icon = isAllowed ? ShieldCheck : isRejected ? ShieldX : ShieldMinus;

  const verb = isAllowed
    ? assistantText.approvalAllowed
    : isRejected
      ? assistantText.approvalDenied
      : card.status === "canceled"
        ? assistantText.canceled
        : card.status === "superseded"
          ? assistantText.replacedByANewMessage
          : assistantText.approvalExpired;

  const scope = isAllowed
    ? card.decisionMode === "approve_session"
      ? assistantText.approvalScopeSession
      : assistantText.approvalScopeOnce
    : "";
  const clock = formatApprovalClock(card.createdAt);
  const rightMeta = [scope, clock].filter(Boolean).join(" · ");
  const rejectReason = isRejected ? extractRejectReason(card) : "";
  const canExpand = hasArgs(card.args) || Boolean(rejectReason);

  return (
    <div data-approval-receipt={card.id} className="space-y-1">
      <button
        type="button"
        disabled={!canExpand}
        aria-expanded={canExpand ? expanded : undefined}
        onClick={() => canExpand && setExpanded((v) => !v)}
        className="flex h-[26px] w-full min-w-0 items-center gap-2 rounded-control text-left text-[13px] text-muted-foreground transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none disabled:cursor-default"
      >
        <Icon className={cn("size-[15px] shrink-0", isAnswered ? "text-muted-foreground" : "text-faint")} aria-hidden />
        <span role="status" className="shrink-0 font-medium text-foreground">
          {verb}
        </span>
        <span className="min-w-0 flex-1 truncate">· {displayName}</span>
        {rightMeta && <span className="shrink-0 text-xs text-faint tabular">{rightMeta}</span>}
      </button>

      {rejectReason && !expanded && (
        <div className="pl-[23px] text-xs text-faint">
          {assistantText.approvalReasonLabel}{colon}{rejectReason}
        </div>
      )}

      {expanded && (
        <div className="space-y-1.5 pl-[23px]">
          {rejectReason && (
            <div className="text-xs text-muted-foreground">
              {assistantText.approvalReasonLabel}{colon}{rejectReason}
            </div>
          )}
          {hasArgs(card.args) && (
            <pre className="max-h-36 overflow-auto rounded-lg bg-muted px-2.5 py-2 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all text-muted-foreground">
              {formatArgsPreview(card.args)}
            </pre>
          )}
        </div>
      )}

      {isAnswered && card.canResume && card.resumeError && (
        <div className="flex h-[26px] items-center gap-2 text-[13px] text-muted-foreground">
          <Clock className="size-3.5 shrink-0 text-faint" aria-hidden />
          <span>{assistantText.paused}</span>
        </div>
      )}
    </div>
  );
}

/** useChatApprovals fetches and live-syncs the Chat session's 4A approval cards. */
export function useChatApprovals(sessionID?: string) {
  const queryClient = useQueryClient();
  const query = useQuery({
    queryKey: ["chat-approvals", sessionID],
    enabled: Boolean(sessionID),
    queryFn: () =>
      unwrap<Schemas["http.ChatApprovalsResp"]>(
        client.GET("/api/v1/chat/sessions/{sessionID}/approvals", {
          params: { path: { sessionID: sessionID! } },
        }),
      ),
    refetchInterval: (q) =>
      q.state.data?.items?.some((c) => c.status === "pending" || c.status === "dispatching") ? 2000 : false,
  });

  const refresh = useCallback(() => {
    if (!sessionID) return;
    void query.refetch();
    void queryClient.invalidateQueries({ queryKey: chatKeys.messages(sessionID) });
    void queryClient.invalidateQueries({ queryKey: chatKeys.workspace(sessionID) });
    void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
  }, [query.refetch, queryClient, sessionID]);

  useEvents(
    useCallback(
      (event) => {
        if (
          sessionID &&
          event.source === `/chat/sessions/${sessionID}` &&
          (event.type === "chat.approval.updated" || event.type === "message.updated")
        ) {
          refresh();
        }
      },
      [refresh, sessionID],
    ),
    refresh,
  );

  return {
    ...query,
    items: query.data?.items ?? [],
    refresh,
  };
}

/** ChatApprovals renders all Chat 4A interactive tool approval cards for the active Chat session. */
export function ChatApprovals({ sessionID }: { sessionID: string }) {
  const approvals = useChatApprovals(sessionID);
  if (approvals.error) {
    return <LoadError resource="approvals" error={approvals.error} onRetry={() => void approvals.refetch()} />;
  }
  if (approvals.items.length === 0) return null;
  return (
    <div className="space-y-3" data-chat-approvals="">
      {approvals.items.map((card) => (
        <ChatApprovalCard key={card.id} card={card} onChanged={approvals.refresh} />
      ))}
    </div>
  );
}
