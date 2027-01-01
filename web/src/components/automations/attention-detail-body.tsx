import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { AlertTriangle, Calendar, CheckCircle2, ChevronRight } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { itemReasonSummary } from "@/components/automations/attention-rail";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { ChatApprovalCard } from "@/components/chat-approvals";
import { QuestionCard } from "@/components/chat-questions";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Input, Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Bot } from "@/lib/api";
import {
  attentionKeys,
  generateApprovalRequestID,
  type AttentionItem,
  type PendingAction,
  type PendingActionEditableField,
} from "@/lib/attention";
import { automationKeys } from "@/lib/automations";
import { botKeys } from "@/lib/bots";
import { modShortcut } from "@/lib/platform";
import { cn } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

const MULTILINE_EDITABLE_FIELDS = new Set([
  "content",
  "body",
  "text",
  "message",
  "description",
  "prompt",
  "note",
  "summary",
  "reason",
]);

function isMultilineEditableField(field: PendingActionEditableField, value: string): boolean {
  if (field.type !== "string") return false;
  return MULTILINE_EDITABLE_FIELDS.has(field.name) || value.includes("\n");
}

function serializeEditableField(field: PendingActionEditableField): string {
  if (field.value === undefined || field.value === null) return "";
  if (field.type === "array" && Array.isArray(field.value)) {
    return field.value.map(String).join(", ");
  }
  return String(field.value);
}

function parseEditableField(field: PendingActionEditableField, raw: string): unknown {
  if (field.type === "array") {
    return raw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
  }
  if (field.type === "number") {
    const n = Number(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (field.type === "boolean") {
    return raw.trim().toLowerCase() === "true";
  }
  return raw;
}

function formatArgValue(val: unknown): { display: string; full: string } {
  if (val === null || val === undefined) return { display: "—", full: "" };
  if (typeof val === "string") return { display: val || "—", full: val };
  if (typeof val === "number" || typeof val === "boolean") {
    const s = String(val);
    return { display: s, full: s };
  }
  try {
    const json = JSON.stringify(val);
    return { display: json, full: json };
  } catch {
    return { display: String(val), full: String(val) };
  }
}

function actionTerminalLabel(state: string): string {
  switch (state) {
    case "succeeded":
      return workbenchText.attentionKindExecuted;
    case "rejected":
      return workbenchText.attentionKindRejected;
    case "expired":
      return workbenchText.attentionKindExpired;
    case "canceled":
      return workbenchText.attentionKindOutboxCanceled;
    case "failed_no_effect":
      return workbenchText.attentionKindFailedNoEffect;
    case "resolved":
      return workbenchText.attentionKindVerified;
    default:
      return state;
  }
}

function extractActionResultSummary(result: unknown): string {
  if (result === null || result === undefined) return "";
  if (typeof result === "string") return result.trim();
  if (typeof result === "number" || typeof result === "boolean") return String(result);
  if (Array.isArray(result)) {
    return result.map((entry) => extractActionResultSummary(entry)).filter(Boolean).join(" · ");
  }
  if (typeof result === "object") {
    const rec = result as Record<string, unknown>;
    for (const key of ["summary", "message", "text"]) {
      const val = rec[key];
      if (typeof val === "string" && val.trim()) return val.trim();
    }
    return Object.entries(rec)
      .filter(([, v]) => v !== null && v !== undefined && v !== "")
      .map(([k, v]) => `${k}: ${formatArgValue(v).display}`)
      .join(" · ");
  }
  return "";
}

function attentionTypeDisplay(item: AttentionItem): { label: string; colorClass: string } {
  if (item.pendingAction) {
    if (item.pendingAction.state === "uncertain" && item.bucket !== "resolved") {
      return { label: workbenchText.attentionRailAttention, colorClass: "text-destructive" };
    }
    return { label: workbenchText.attentionRailActions, colorClass: "text-warning" };
  }
  if (item.kind === "chat_approval") {
    return { label: workbenchText.attentionRailActions, colorClass: "text-warning" };
  }
  if (item.kind === "chat_question") {
    return { label: workbenchText.attentionRailQuestions, colorClass: "text-primary" };
  }
  return { label: workbenchText.attentionRailAttention, colorClass: "text-destructive" };
}

type ActionSubmitKind = "approve" | "reject" | "mark_resolved" | "resolve_and_recreate" | null;
type ActionErrorState = { message: string } | { state: string } | null;

export interface AttentionActionController {
  action: PendingAction;
  isPending: boolean;
  isUncertain: boolean;
  isTerminal: boolean;
  editableFields: PendingActionEditableField[];
  fieldDrafts: Record<string, string>;
  setFieldDraft: (name: string, value: string) => void;
  note: string;
  setNote: (value: string) => void;
  submitting: ActionSubmitKind;
  errorText: string;
  decide: (decision: "approve" | "reject") => Promise<void>;
  resolve: (resolveAction: "mark_resolved" | "resolve_and_recreate") => Promise<void>;
}

/**
 * useAttentionActionController manages pending/uncertain action approval state and
 * binds Cmd/Ctrl+Enter to the primary header action (SPEC §3.7, D-49, M9).
 */
export function useAttentionActionController(
  item: AttentionItem | undefined,
  { onChanged, onCompleted }: { onChanged: () => void; onCompleted?: () => void },
): AttentionActionController | null {
  const action = item?.pendingAction;
  const isResolvedBucket = item?.bucket === "resolved";
  const isPending = Boolean(action && !isResolvedBucket && action.state === "pending");
  const isUncertain = Boolean(action && !isResolvedBucket && action.state === "uncertain");
  const isTerminal = Boolean(action) && !isPending && !isUncertain;

  const actionKey = `${action?.id ?? ""}:${action?.state ?? ""}`;
  const actionID = action?.id ?? "";
  const [trackedKey, setTrackedKey] = useState(actionKey);
  const [trackedID, setTrackedID] = useState(actionID);
  const [fieldDrafts, setFieldDrafts] = useState<Record<string, string>>(() => {
    const init: Record<string, string> = {};
    for (const f of action?.editableFields ?? []) {
      init[f.name] = serializeEditableField(f);
    }
    return init;
  });
  const [note, setNote] = useState("");
  const [submitting, setSubmitting] = useState<ActionSubmitKind>(null);
  const [error, setError] = useState<ActionErrorState>(null);

  const mountedRef = useRef(true);
  const activeActionIDRef = useRef(actionID);
  activeActionIDRef.current = actionID;
  const reqSeqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  if (trackedKey !== actionKey) {
    setTrackedKey(actionKey);
    const init: Record<string, string> = {};
    for (const f of action?.editableFields ?? []) {
      init[f.name] = serializeEditableField(f);
    }
    setFieldDrafts(init);
    setSubmitting(null);
    if (trackedID !== actionID) {
      setTrackedID(actionID);
      reqSeqRef.current += 1;
      setNote("");
      setError(null);
    }
  }

  const editableFields = useMemo(() => action?.editableFields ?? [], [action?.editableFields]);

  const collectEditedArgs = (): Record<string, unknown> | undefined => {
    const diff: Record<string, unknown> = {};
    for (const f of editableFields) {
      const currentRaw = fieldDrafts[f.name] ?? serializeEditableField(f);
      const origRaw = serializeEditableField(f);
      if (currentRaw !== origRaw) {
        diff[f.name] = parseEditableField(f, currentRaw);
      }
    }
    return Object.keys(diff).length > 0 ? diff : undefined;
  };

  const decide = async (decision: "approve" | "reject") => {
    if (!action || !isPending || submitting) return;
    const targetActionID = action.id;
    const seq = ++reqSeqRef.current;
    const isCurrent = () =>
      mountedRef.current && activeActionIDRef.current === targetActionID && reqSeqRef.current === seq;
    setSubmitting(decision);
    setError(null);
    try {
      const editedArgs = decision === "approve" ? collectEditedArgs() : undefined;
      const updated = await unwrap<PendingAction>(
        client.POST("/api/v1/pending-actions/{actionID}/decision", {
          params: { path: { actionID: targetActionID } },
          body: {
            decision,
            requestID: generateApprovalRequestID(),
            ...(editedArgs ? { editedArgs } : {}),
            ...(decision === "reject" && note.trim() ? { rejectReason: note.trim() } : {}),
          },
        }),
      );
      const completed =
        (decision === "approve" && updated.state === "succeeded") ||
        (decision === "reject" && updated.state === "rejected");
      if (completed) {
        toast.success(
          liveCopy(() =>
            decision === "approve" ? workbenchText.actionApprovedToast : workbenchText.actionRejectedToast,
          ),
        );
        onChanged();
        if (isCurrent()) {
          onCompleted?.();
        }
      } else {
        const failureMsg = updated.errorMessage?.trim();
        if (isCurrent()) {
          setError(failureMsg ? { message: failureMsg } : { state: updated.state });
          toast.error(
            liveCopy(() =>
              failureMsg || formatMessage(workbenchText.actionStateUpdatedToast, { state: updated.state }),
            ),
          );
        }
        onChanged();
      }
    } catch (e) {
      const msg = errorMessage(e);
      if (isCurrent()) {
        setError({ message: msg });
        toast.error(msg);
      }
      onChanged();
    } finally {
      if (isCurrent()) {
        setSubmitting(null);
      }
    }
  };

  const resolve = async (resolveAction: "mark_resolved" | "resolve_and_recreate") => {
    if (!action || !isUncertain || submitting) return;
    const targetActionID = action.id;
    const seq = ++reqSeqRef.current;
    const isCurrent = () =>
      mountedRef.current && activeActionIDRef.current === targetActionID && reqSeqRef.current === seq;
    setSubmitting(resolveAction);
    setError(null);
    try {
      await unwrap(
        client.POST("/api/v1/pending-actions/{actionID}/resolve", {
          params: { path: { actionID: targetActionID } },
          body: {
            action: resolveAction,
            requestID: generateApprovalRequestID(),
            ...(note.trim() ? { note: note.trim() } : {}),
          },
        }),
      );
      toast.success(
        liveCopy(() =>
          resolveAction === "mark_resolved"
            ? workbenchText.actionMarkedResolvedToast
            : workbenchText.actionResolvedRebuiltToast,
        ),
      );
      onChanged();
      if (isCurrent()) {
        onCompleted?.();
      }
    } catch (e) {
      const msg = errorMessage(e);
      if (isCurrent()) {
        setError({ message: msg });
        toast.error(msg);
      }
      onChanged();
    } finally {
      if (isCurrent()) {
        setSubmitting(null);
      }
    }
  };

  const primaryRef = useRef<() => void>(() => {});
  primaryRef.current = () => {
    if (isPending) void decide("approve");
    else if (isUncertain) void resolve("resolve_and_recreate");
  };

  useEffect(() => {
    if (!isPending && !isUncertain) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && !event.altKey && !event.shiftKey) {
        if (document.querySelector('[role="dialog"], [role="alertdialog"]')) return;
        event.preventDefault();
        primaryRef.current();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [isPending, isUncertain]);

  if (!action) return null;

  const errorText = error
    ? "message" in error
      ? error.message
      : formatMessage(workbenchText.actionStateUpdatedToast, { state: error.state })
    : "";

  return {
    action,
    isPending,
    isUncertain,
    isTerminal,
    editableFields,
    fieldDrafts,
    setFieldDraft: (name, value) => setFieldDrafts((prev) => ({ ...prev, [name]: value })),
    note,
    setNote,
    submitting,
    errorText,
    decide,
    resolve,
  };
}

/** PendingActionHeaderActions renders the 44px top-bar actions for pending or uncertain actions. */
export function PendingActionHeaderActions({ ctrl }: { ctrl: AttentionActionController }) {
  useLocale();
  if (ctrl.isTerminal) return null;

  if (ctrl.isPending) {
    return (
      <>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          className="text-sidebar-foreground hover:bg-destructive-soft hover:text-destructive"
          loading={ctrl.submitting === "reject"}
          disabled={ctrl.submitting !== null}
          onClick={() => void ctrl.decide("reject")}
        >
          {workbenchText.actionReject}
        </Button>
        <Button
          type="button"
          size="sm"
          className="gap-1.5"
          loading={ctrl.submitting === "approve"}
          disabled={ctrl.submitting !== null}
          onClick={() => void ctrl.decide("approve")}
        >
          <span>{workbenchText.actionApprove}</span>
          <kbd
            aria-hidden
            className="rounded-chip bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] leading-none opacity-85"
          >
            {modShortcut("↵")}
          </kbd>
        </Button>
      </>
    );
  }

  return (
    <>
      <Button
        type="button"
        size="sm"
        variant="ghost"
        loading={ctrl.submitting === "mark_resolved"}
        disabled={ctrl.submitting !== null}
        onClick={() => void ctrl.resolve("mark_resolved")}
      >
        {workbenchText.actionMarkResolved}
      </Button>
      <Button
        type="button"
        size="sm"
        className="gap-1.5"
        loading={ctrl.submitting === "resolve_and_recreate"}
        disabled={ctrl.submitting !== null}
        onClick={() => void ctrl.resolve("resolve_and_recreate")}
      >
        <span>{workbenchText.actionResolveAndRebuild}</span>
        <kbd
          aria-hidden
          className="rounded-chip bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] leading-none opacity-85"
        >
          {modShortcut("↵")}
        </kbd>
      </Button>
    </>
  );
}

/** ExpiredOnceHeaderActions renders Delete Rule and Set a New Time in the 44px top bar. */
export function ExpiredOnceHeaderActions({
  item,
  onChanged,
  onCompleted,
}: {
  item: AttentionItem;
  onChanged: () => void;
  onCompleted?: () => void;
}) {
  useLocale();
  const queryClient = useQueryClient();
  const [confirmOpen, setConfirmOpen] = useState(false);
  const alert = item.automationAlert;
  if (!alert) return null;

  return (
    <>
      <Button
        type="button"
        size="sm"
        variant="ghost"
        className="text-sidebar-foreground hover:bg-destructive-soft hover:text-destructive"
        onClick={() => setConfirmOpen(true)}
      >
        {workbenchText.actionDeleteRule}
      </Button>
      <Button asChild type="button" size="sm" className="gap-1.5">
        <Link to="/automations/$automationID/edit" params={{ automationID: alert.automationID }}>
          <Calendar className="size-3.5" aria-hidden />
          <span>{workbenchText.actionRescheduleNewTime}</span>
        </Link>
      </Button>

      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={formatMessage(automationsText.deleteAutomation, { name: alert.name })}
        description={automationsText.onlyAutomationSettingsAreDeleted}
        confirmLabel={automationsText.delete}
        onConfirm={async () => {
          await unwrap(
            client.DELETE("/api/v1/automations/{automationID}", {
              params: { path: { automationID: alert.automationID } },
            }),
          );
          void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
          void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
          void queryClient.invalidateQueries({ queryKey: botKeys.all() });
          toast.success(liveCopy(() => automationsText.automationDeleted));
          onChanged();
          onCompleted?.();
        }}
      />
    </>
  );
}

function PendingActionBody({ ctrl }: { ctrl: AttentionActionController }) {
  useLocale();
  const { action, isPending, isUncertain, isTerminal, editableFields, fieldDrafts, setFieldDraft } = ctrl;
  const effectiveArgs = (action.editedArgs ?? action.args ?? {}) as Record<string, unknown>;
  const editableMap = new Map(editableFields.map((f) => [f.name, f] as const));
  const argKeys = Array.from(new Set([...Object.keys(effectiveArgs), ...editableFields.map((f) => f.name)]));

  const terminalSucceeded = action.state === "succeeded" || action.state === "resolved";
  const terminalFailed = action.state === "failed_no_effect" || action.state === "expired";
  const resultSummary = isTerminal ? extractActionResultSummary(action.result) : "";
  const rejectReason = isTerminal ? (action.rejectReason?.trim() ?? "") : "";
  const errorMsg = isTerminal ? (action.errorMessage?.trim() ?? "") : "";

  return (
    <div data-pending-action-detail={action.id} className="flex flex-col gap-4">
      {isTerminal && (
        <div
          role={terminalFailed ? "alert" : undefined}
          data-attention-resolved-banner=""
          className={cn(
            "flex flex-col gap-1 rounded-lg px-3 py-2.5 text-[12.5px]",
            terminalSucceeded
              ? "bg-success-soft text-success"
              : terminalFailed
                ? "bg-destructive-soft text-destructive"
                : "bg-muted text-sidebar-foreground",
          )}
        >
          <div className="flex items-center gap-2 font-medium">
            {terminalSucceeded ? (
              <CheckCircle2 className="size-4 shrink-0" aria-hidden />
            ) : (
              <AlertTriangle className="size-4 shrink-0" aria-hidden />
            )}
            <span>{actionTerminalLabel(action.state)}</span>
          </div>
          {resultSummary && (
            <p data-attention-result-summary="" className="m-0 pl-6 text-xs text-foreground">
              {resultSummary}
            </p>
          )}
          {rejectReason && (
            <p data-attention-reject-reason="" className="m-0 pl-6 text-xs text-foreground">
              {rejectReason}
            </p>
          )}
          {errorMsg && (
            <p className="m-0 pl-6 text-xs text-destructive">{errorMsg}</p>
          )}
        </div>
      )}

      <section data-attention-will-execute="" className="flex flex-col gap-2">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h2 className="m-0 text-xs font-semibold text-foreground">
            {workbenchText.attentionWillExecuteHeading}
          </h2>
          {action.toolTitle && (
            <span className="text-xs text-muted-foreground">{action.toolTitle}</span>
          )}
        </div>

        <div className="overflow-hidden rounded-lg border border-border-subtle bg-background">
          {argKeys.length === 0 ? (
            <div className="px-3.5 py-3 text-xs text-muted-foreground">{workbenchText.attentionEmptyArgs}</div>
          ) : (
            <dl className="m-0 divide-y divide-border-subtle">
              {argKeys.map((key) => {
                const editableField = isPending ? editableMap.get(key) : undefined;
                if (editableField) {
                  const inputId = `${action.id}-edit-${editableField.name}`;
                  const currentValue = fieldDrafts[editableField.name] ?? serializeEditableField(editableField);
                  const multiline = isMultilineEditableField(editableField, currentValue);
                  return (
                    <div key={key} className="grid gap-1.5 px-3.5 py-2.5 sm:grid-cols-[140px_minmax(0,1fr)] sm:items-start">
                      <dt className="m-0 pt-1.5 text-xs text-muted-foreground">
                        <label htmlFor={inputId}>{editableField.title || editableField.name}</label>
                      </dt>
                      <dd className="m-0 min-w-0">
                        {multiline ? (
                          <Textarea
                            id={inputId}
                            rows={3}
                            disabled={ctrl.submitting !== null}
                            value={currentValue}
                            onChange={(e) => setFieldDraft(editableField.name, e.target.value)}
                          />
                        ) : (
                          <Input
                            id={inputId}
                            disabled={ctrl.submitting !== null}
                            value={currentValue}
                            onChange={(e) => setFieldDraft(editableField.name, e.target.value)}
                          />
                        )}
                      </dd>
                    </div>
                  );
                }

                const { display, full } = formatArgValue(effectiveArgs[key]);
                return (
                  <div key={key} className="grid gap-1 px-3.5 py-2.5 sm:grid-cols-[140px_minmax(0,1fr)] sm:items-baseline">
                    <dt className="m-0 truncate text-xs text-muted-foreground">{key}</dt>
                    <dd
                      title={full || undefined}
                      className="m-0 min-w-0 truncate text-[12.5px] text-foreground"
                    >
                      {display}
                    </dd>
                  </div>
                );
              })}
            </dl>
          )}
        </div>
      </section>

      {!isTerminal && action.errorMessage && (
        <div role="alert" className="rounded-lg bg-destructive-soft px-3 py-2 text-xs text-destructive">
          {action.errorMessage}
        </div>
      )}

      {!isTerminal && ctrl.errorText && (
        <div role="alert" className="rounded-lg bg-destructive-soft px-3 py-2 text-xs text-destructive">
          {ctrl.errorText}
        </div>
      )}

      {(isPending || isUncertain) && (
        <Input
          aria-label={isUncertain ? workbenchText.actionNotePlaceholderUncertain : workbenchText.actionNotePlaceholderOptional}
          placeholder={isUncertain ? workbenchText.actionNotePlaceholderUncertain : workbenchText.actionNotePlaceholderOptional}
          disabled={ctrl.submitting !== null}
          value={ctrl.note}
          onChange={(e) => ctrl.setNote(e.target.value)}
        />
      )}
    </div>
  );
}

/**
 * AttentionDetailArticle renders the unified single-column article shell for all
 * non-outbox Attention items (SPEC §2.6 & §3.7, D-49).
 */
export function AttentionDetailArticle({
  item,
  actionCtrl,
  onChanged,
  onCompleted,
}: {
  item: AttentionItem;
  actionCtrl: AttentionActionController | null;
  onChanged: () => void;
  onCompleted?: () => void;
}) {
  useLocale();
  const queryClient = useQueryClient();
  const typeMeta = attentionTypeDisplay(item);
  const chatSessionID = item.chatApproval?.sessionID || item.chatQuestion?.sessionID || "";
  const runID = item.runID?.trim() || "";
  const botID = item.botID?.trim() || item.automationAlert?.botID?.trim() || "";
  const cachedBots = queryClient.getQueryData<Bot[]>(botKeys.list());
  const matchedBot = botID ? cachedBots?.find((entry) => entry.id === botID) : undefined;
  const botDisplayName = item.botName?.trim() || item.automationAlert?.botName?.trim() || matchedBot?.name?.trim() || "";
  const ruleDisplayName = item.automationName?.trim() || "";
  const hasRuleContext = Boolean(
    ruleDisplayName || item.automationID?.trim() || item.automationAlert?.automationID?.trim(),
  );
  const fromName = botDisplayName
    ? botDisplayName
    : hasRuleContext
      ? workbenchText.rulesStandalone
      : item.kind === "chat_approval"
        ? workbenchText.actionFromChatApproval
        : item.kind === "chat_question"
          ? workbenchText.actionFromChatQuestion
          : workbenchText.attentionFromSystem;
  const reasonText = itemReasonSummary(item) || item.summary || "";

  return (
    <article
      data-attention-detail-article=""
      className="mx-auto box-content flex max-w-(--doc-width) flex-col gap-[18px] px-6 pt-7 pb-12 sm:px-10"
    >
      <div className="flex flex-col gap-1.5">
        <span className={cn("text-xs font-medium", typeMeta.colorClass)}>{typeMeta.label}</span>
        <p
          title={item.title}
          className="m-0 line-clamp-2 text-[20px] font-semibold leading-[1.45] text-foreground"
        >
          {item.title}
        </p>
      </div>

      <dl className="m-0 -mt-1.5 grid grid-cols-[44px_minmax(0,1fr)] text-[12.5px]">
        <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
          {workbenchText.attentionFromLabel}
        </dt>
        <dd data-attention-from="" className="m-0 flex min-w-0 flex-wrap items-center gap-1.5 leading-[26px]">
          {botDisplayName ? (
            <BotAvatar
              id={matchedBot?.id || botID || undefined}
              avatar={matchedBot?.avatar}
              name={botDisplayName}
              disabled={matchedBot ? !matchedBot.enabled : false}
              size="sm"
            />
          ) : hasRuleContext ? (
            <span
              aria-hidden="true"
              className="inline-flex size-4 shrink-0 items-center justify-center rounded-[4px] bg-muted text-[9.5px] font-semibold text-sidebar-foreground"
            >
              {workbenchText.rulesStandaloneInitial}
            </span>
          ) : null}
          <span className="font-medium text-foreground">{fromName}</span>
          {ruleDisplayName && (
            <>
              <span aria-hidden="true" className="text-muted-foreground">
                ·
              </span>
              <span className="text-muted-foreground">{ruleDisplayName}</span>
            </>
          )}
          {runID && (
            <Link
              to="/runs/$runID"
              params={{ runID }}
              className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline"
            >
              <span>{workbenchText.attentionViewRun}</span>
              <ChevronRight className="size-3.5" aria-hidden />
            </Link>
          )}
          {chatSessionID && (
            <Link
              to="/assistant/$sessionID"
              params={{ sessionID: chatSessionID }}
              className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline"
            >
              <span>{workbenchText.attentionOpenInChat}</span>
              <ChevronRight className="size-3.5" aria-hidden />
            </Link>
          )}
        </dd>

        {reasonText && (
          <>
            <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
              {workbenchText.attentionReasonLabel}
            </dt>
            <dd className="m-0 flex min-w-0 flex-wrap items-center leading-[26px] text-sidebar-foreground">
              {reasonText}
            </dd>
          </>
        )}
      </dl>

      {actionCtrl && <PendingActionBody ctrl={actionCtrl} />}

      {!actionCtrl && item.kind === "automation_expired_once" && item.automationAlert && (
        <p
          data-automation-alert-body={item.automationAlert.automationID}
          className="m-0 rounded-lg bg-destructive-soft px-3.5 py-2.5 text-[13px] leading-[1.7] text-destructive"
        >
          {workbenchText.actionExpiredOnceDefaultDesc}
        </p>
      )}

      {!actionCtrl && item.kind === "chat_approval" && item.chatApproval && (
        <ChatApprovalCard card={item.chatApproval} onChanged={onChanged} onCompleted={onCompleted} />
      )}

      {!actionCtrl && item.kind === "chat_question" && item.chatQuestion && (
        <div data-chat-question-attention-card={item.chatQuestion.id}>
          <QuestionCard card={item.chatQuestion} onChanged={onChanged} onCompleted={onCompleted} />
        </div>
      )}
    </article>
  );
}
