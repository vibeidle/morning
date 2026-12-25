import { useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Check, ChevronDown, ChevronUp, Clock, RotateCw, X } from "lucide-react";
import { useCallback, useEffect, useRef, useState, type KeyboardEvent } from "react";
import { Button } from "@/components/ui/button";
import { LoadError } from "@/components/ui/display";
import { Input, Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { attentionKeys } from "@/lib/attention";
import { chatKeys, shouldFocusDock } from "@/lib/chat-session";
import { useEvents } from "@/lib/events";
import { cn } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

export type ChatQuestionCard = Schemas["http.ChatQuestionResp"];
type QuestionItem = Schemas["http.QuestionResp"];
type Answer = Schemas["http.QuestionAnswerValue"];
type SavedAnswer = Schemas["http.QuestionAnswerResp"];

type DraftEntry = {
  optionIDs: string[];
  text: string;
  /** For single-select questions, tracks whether the custom row is the active choice while preserving custom text when switching back to a preset. */
  customActive: boolean;
};

/** isQuestionActive reports whether a question card belongs in the bottom Dock rather than settled in-stream. */
export function isQuestionActive(card: ChatQuestionCard): boolean {
  return card.status === "pending" || (card.status === "answered" && card.canResume && Boolean(card.resumeError));
}

function buildInitialDraft(questions: readonly QuestionItem[]): Record<string, DraftEntry> {
  const map: Record<string, DraftEntry> = {};
  for (const q of questions) {
    map[q.id] = { optionIDs: [], text: "", customActive: false };
  }
  return map;
}

function entryHasAnswer(q: QuestionItem, entry: DraftEntry | undefined): boolean {
  if (!entry) return false;
  if (q.type === "single") {
    return entry.customActive ? entry.text.trim().length > 0 : entry.optionIDs.length > 0;
  }
  if (q.type === "multi") {
    return entry.optionIDs.length > 0 || entry.text.trim().length > 0;
  }
  return entry.text.trim().length > 0;
}

function toWireAnswers(questions: readonly QuestionItem[], draft: Record<string, DraftEntry>): Answer[] {
  return questions.map((q) => {
    const entry = draft[q.id] ?? { optionIDs: [], text: "", customActive: false };
    if (q.type === "single") {
      return entry.customActive
        ? { questionID: q.id, optionIDs: [], text: entry.text }
        : { questionID: q.id, optionIDs: entry.optionIDs, text: "" };
    }
    return { questionID: q.id, optionIDs: entry.optionIDs, text: entry.text };
  });
}

function formatSavedAnswer(q: QuestionItem, answer?: SavedAnswer): string {
  if (q.type === "secret" || (answer && "secret" in answer && answer.secret === "stored")) {
    return assistantText.secretStoredShort;
  }
  if (!answer) return "—";
  const parts: string[] = [];
  if (answer.optionIDs?.length) {
    for (const id of answer.optionIDs) {
      const opt = q.options?.find((o) => o.id === id);
      parts.push(opt?.label || id);
    }
  }
  if (answer.text?.trim()) {
    parts.push(answer.text.trim());
  }
  return parts.length > 0 ? parts.join(assistantText.listSeparator) : "—";
}

function isEditableElement(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return target.tagName === "INPUT" || target.tagName === "TEXTAREA" || target.isContentEditable;
}

export type QuestionCardProps = {
  card: ChatQuestionCard;
  onChanged: () => void;
  onCompleted?: () => void;
  dock?: boolean;
  collapsed?: boolean;
  onCollapsedChange?: (collapsed: boolean) => void;
};

/**
 * QuestionCard answers one questionnaire; a secret answer is cleared from the page once stored.
 * Supports bottom Dock presentation (step bars, 1-9 quick select, 200ms single-select auto-advance,
 * Esc collapse with draft retention, resume-error retry) as well as standalone attention detail usage.
 */
export function QuestionCard({
  card,
  onChanged,
  onCompleted,
  dock = false,
  collapsed = false,
  onCollapsedChange,
}: QuestionCardProps) {
  useLocale();
  const [draft, setDraft] = useState<Record<string, DraftEntry>>(() => buildInitialDraft(card.questions));
  const [step, setStep] = useState(0);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const submittingRef = useRef(false);
  const autoAdvanceRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const customInputRef = useRef<HTMLInputElement>(null);
  const optionRefs = useRef<Array<HTMLElement | null>>([]);
  const sectionRef = useRef<HTMLElement>(null);
  const expandBtnRef = useRef<HTMLButtonElement>(null);
  const prevCollapsedRef = useRef(collapsed);

  const clearAutoAdvance = useCallback(() => {
    if (autoAdvanceRef.current !== null) {
      clearTimeout(autoAdvanceRef.current);
      autoAdvanceRef.current = null;
    }
  }, []);

  useEffect(() => () => clearAutoAdvance(), [clearAutoAdvance]);

  const total = card.questions.length;
  const safeStep = Math.max(0, Math.min(step, Math.max(0, total - 1)));
  const currentQ = card.questions[safeStep];
  const editable = card.status === "pending" && card.canAnswer;

  useEffect(() => {
    const wasCollapsed = prevCollapsedRef.current;
    prevCollapsedRef.current = collapsed;
    if (!dock || card.status !== "pending") return;
    if (!shouldFocusDock(sectionRef.current)) return;
    if (collapsed) {
      if (!wasCollapsed) {
        expandBtnRef.current?.focus();
      }
      return;
    }
    const focusTarget =
      optionRefs.current.find((el): el is HTMLElement => el !== null && !(el as HTMLButtonElement).disabled) ??
      sectionRef.current?.querySelector<HTMLElement>("textarea:not(:disabled), input:not(:disabled)") ??
      sectionRef.current;
    focusTarget?.focus();
  }, [dock, collapsed, safeStep, card.id, card.status, editable]);

  const act = useCallback(
    async (kind: "answer" | "cancel" | "resume") => {
      if (submittingRef.current) return;
      clearAutoAdvance();
      submittingRef.current = true;
      setSaving(true);
      setError("");
      try {
        const path = { sessionID: card.sessionID, questionID: card.id };
        if (kind === "answer") {
          const answers = toWireAnswers(card.questions, draft);
          await unwrap(
            client.POST("/api/v1/chat/sessions/{sessionID}/questions/{questionID}/answer", {
              params: { path },
              body: { answers },
            }),
          );
          setDraft((prev) => {
            const next = { ...prev };
            for (const q of card.questions) {
              if (q.type === "secret" && next[q.id]) {
                next[q.id] = { ...next[q.id], text: "" };
              }
            }
            return next;
          });
        } else if (kind === "cancel") {
          await unwrap(
            client.POST("/api/v1/chat/sessions/{sessionID}/cancel", {
              params: { path, query: { questionID: card.id } },
            }),
          );
        } else {
          await unwrap(
            client.POST("/api/v1/chat/sessions/{sessionID}/questions/{questionID}/resume", {
              params: { path },
            }),
          );
        }
        onChanged();
        onCompleted?.();
      } catch (e) {
        setError(errorMessage(e));
      } finally {
        submittingRef.current = false;
        setSaving(false);
      }
    },
    [card.id, card.questions, card.sessionID, clearAutoAdvance, draft, onChanged, onCompleted],
  );

  if (card.status === "answered" && card.resumeError) {
    return (
      <section
        aria-label={assistantText.assistantQuestion}
        data-question-resume-bar={card.id}
        className={cn(
          "flex flex-col gap-2 rounded-dialog border border-border bg-card p-2 pl-3.5",
          dock && "shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200",
        )}
      >
        <div className="flex min-h-[30px] items-center gap-2.5">
          <AlertTriangle className="size-[15px] shrink-0 text-destructive" aria-hidden />
          <span role="alert" title={card.resumeError} className="min-w-0 flex-1 text-[13px] leading-snug text-foreground">
            {assistantText.questionResumeFailed}
          </span>
          {card.canResume && (
            <Button
              type="button"
              size="sm"
              disabled={saving}
              onClick={() => void act("resume")}
              className="h-[30px] shrink-0 gap-1.5 rounded-lg px-3 text-xs"
            >
              <RotateCw className={cn("size-3.5", saving && "animate-spin")} aria-hidden />
              <span>{saving ? assistantText.retrying : assistantText.retry}</span>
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

  if (card.status !== "pending") {
    const statusText = {
      answered: assistantText.answered,
      canceled: assistantText.canceled,
      superseded: assistantText.replacedByANewMessage,
      expired: assistantText.conversationEnded,
    }[card.status];

    return (
      <section aria-label={assistantText.assistantQuestion} className="space-y-2 rounded-lg border bg-card p-4">
        <p role="status" className="text-xs font-medium text-muted-foreground">
          {statusText}
        </p>
        {card.status === "answered" && (
          <div className="space-y-1.5 border-l-2 border-border pl-3">
            {card.questions.map((q) => {
              const saved = card.answers?.find((a) => a.questionID === q.id);
              const isSecret = q.type === "secret" || Boolean(saved && "secret" in saved && saved.secret === "stored");
              return (
                <div key={q.id} className="flex gap-3 text-[13px] leading-5">
                  <span className="shrink-0 text-faint">{q.header || q.question}</span>
                  <span className="min-w-0 flex-1 whitespace-pre-wrap break-words text-foreground">
                    {isSecret ? assistantText.secretStored : formatSavedAnswer(q, saved)}
                  </span>
                </div>
              );
            })}
          </div>
        )}
      </section>
    );
  }

  if (dock && collapsed) {
    const label =
      total > 1
        ? `${assistantText.waitingForYourAnswer} · ${safeStep + 1} / ${total}`
        : assistantText.waitingForYourAnswer;
    return (
      <div
        role="region"
        aria-label={assistantText.assistantQuestion}
        data-dock-collapsed="question"
        className="flex min-h-[46px] items-center gap-2.5 rounded-dialog border border-border bg-card py-2 pr-2 pl-3.5 shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200"
      >
        <span
          aria-hidden
          className="size-2 shrink-0 animate-pulse rounded-full border-[1.5px] border-foreground"
        />
        <span className="min-w-0 flex-1 truncate text-[13px] text-foreground tabular">{label}</span>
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

  if (!editable) {
    return (
      <section
        ref={sectionRef}
        tabIndex={dock ? -1 : undefined}
        role={dock ? "dialog" : undefined}
        aria-label={assistantText.assistantQuestion}
        data-chat-question-card={card.id}
        onKeyDown={(e) => {
          if (e.key === "Escape" && dock && onCollapsedChange) {
            e.preventDefault();
            onCollapsedChange(true);
          }
        }}
        className={cn(
          "rounded-dialog border border-border bg-card outline-none",
          dock && "shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200",
        )}
      >
        <div className="flex h-10 items-center gap-2.5 border-b border-border-subtle pr-2 pl-4">
          <span className="inline-flex items-center gap-2 text-[13px] font-medium text-foreground">
            <span
              aria-hidden
              className="size-2 shrink-0 animate-pulse rounded-full border-[1.5px] border-foreground"
            />
            <span>{assistantText.waitingForYourAnswer}</span>
          </span>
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
        <div className="space-y-4 px-4 py-3">
          <p className="text-xs text-muted-foreground">{assistantText.onlyTheOriginalCallerCan}</p>
          {card.questions.map((q, qIdx) => (
            <fieldset key={q.id} disabled className="space-y-1.5">
              <legend className="text-sm font-medium text-foreground">
                {total > 1 ? `${qIdx + 1}. ` : ""}
                {q.question}
              </legend>
              {(q.type === "single" || q.type === "multi") && q.options && (
                <div className="flex flex-col gap-1">
                  {q.options.map((opt, idx) => (
                    <div
                      key={opt.id}
                      className="flex min-h-[38px] items-center gap-2.5 rounded-lg border border-border-subtle px-2.5 text-sm text-muted-foreground opacity-75"
                    >
                      <span
                        aria-hidden
                        className="grid size-5 shrink-0 place-items-center rounded-[5px] border border-border text-xs tabular"
                      >
                        {idx + 1}
                      </span>
                      <span className="min-w-0 flex-1">
                        <span>{opt.label}</span>
                        {opt.description && <span className="ml-2 text-xs text-faint">{opt.description}</span>}
                      </span>
                    </div>
                  ))}
                </div>
              )}
              {q.type === "text" && (
                <Textarea
                  aria-label={q.question}
                  placeholder={assistantText.enterAnswerPlaceholder}
                  disabled
                  value=""
                  readOnly
                  rows={2}
                />
              )}
              {q.type === "secret" && (
                <Input
                  type="password"
                  aria-label={q.question}
                  disabled
                  value=""
                  readOnly
                />
              )}
            </fieldset>
          ))}
        </div>
      </section>
    );
  }

  if (!currentQ) return null;

  const entry = draft[currentQ.id] ?? { optionIDs: [], text: "", customActive: false };
  const currentOptions = currentQ.options ?? [];
  const isLastStep = safeStep >= total - 1;
  const currentAnswered = entryHasAnswer(currentQ, entry);

  function pickPreset(q: QuestionItem, optionID: string) {
    if (!editable || saving) return;
    if (q.type === "single") {
      const hadTimer = autoAdvanceRef.current !== null;
      clearAutoAdvance();
      setDraft((prev) => {
        const cur = prev[q.id] ?? { optionIDs: [], text: "", customActive: false };
        return {
          ...prev,
          [q.id]: { ...cur, optionIDs: [optionID], customActive: false },
        };
      });
      if (!hadTimer && safeStep < total - 1) {
        autoAdvanceRef.current = setTimeout(() => {
          autoAdvanceRef.current = null;
          setStep((prev) => Math.min(total - 1, prev + 1));
        }, 200);
      }
      return;
    }
    if (q.type === "multi") {
      clearAutoAdvance();
      setDraft((prev) => {
        const cur = prev[q.id] ?? { optionIDs: [], text: "", customActive: false };
        const exists = cur.optionIDs.includes(optionID);
        return {
          ...prev,
          [q.id]: {
            ...cur,
            optionIDs: exists ? cur.optionIDs.filter((id) => id !== optionID) : [...cur.optionIDs, optionID],
          },
        };
      });
    }
  }

  function updateCustomText(q: QuestionItem, value: string) {
    if (!editable || saving) return;
    clearAutoAdvance();
    setDraft((prev) => {
      const cur = prev[q.id] ?? { optionIDs: [], text: "", customActive: false };
      if (q.type === "single") {
        const hasText = value.length > 0;
        return {
          ...prev,
          [q.id]: {
            ...cur,
            text: value,
            customActive: hasText,
            optionIDs: hasText ? [] : cur.optionIDs,
          },
        };
      }
      if (q.type === "multi") {
        return {
          ...prev,
          [q.id]: {
            ...cur,
            text: value,
            customActive: value.trim().length > 0,
          },
        };
      }
      return {
        ...prev,
        [q.id]: { ...cur, text: value },
      };
    });
  }

  function goPrev() {
    clearAutoAdvance();
    setStep((prev) => Math.max(0, prev - 1));
  }

  function goNextOrSubmit() {
    if (!editable || saving || !currentAnswered) return;
    clearAutoAdvance();
    if (!isLastStep) {
      setStep((prev) => Math.min(total - 1, prev + 1));
    } else {
      void act("answer");
    }
  }

  function handleKeyDown(e: KeyboardEvent<HTMLElement>) {
    if (e.key === "Escape") {
      clearAutoAdvance();
      if (dock && onCollapsedChange) {
        e.preventDefault();
        onCollapsedChange(true);
      }
      return;
    }
    if (!editable || saving) return;

    const inInput = isEditableElement(e.target);

    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      if (e.target instanceof HTMLElement && e.target.tagName === "TEXTAREA") return;
      if (e.target instanceof HTMLElement && e.target.tagName === "BUTTON") return;
      if (currentAnswered) {
        e.preventDefault();
        goNextOrSubmit();
      }
      return;
    }

    if (!inInput && !e.metaKey && !e.ctrlKey && !e.altKey && /^[1-9]$/.test(e.key)) {
      if (currentQ.type === "single" || currentQ.type === "multi") {
        const idx = Number(e.key) - 1;
        if (idx < currentOptions.length) {
          e.preventDefault();
          pickPreset(currentQ, currentOptions[idx].id);
          return;
        }
        if (idx === currentOptions.length && customInputRef.current) {
          e.preventDefault();
          customInputRef.current.focus();
          return;
        }
      }
    }

    if (!inInput && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      const items = optionRefs.current.filter((el): el is HTMLElement => el !== null);
      if (items.length === 0) return;
      e.preventDefault();
      const activeIdx = items.indexOf(document.activeElement as HTMLElement);
      const nextIdx =
        e.key === "ArrowDown"
          ? activeIdx < 0
            ? 0
            : (activeIdx + 1) % items.length
          : activeIdx <= 0
            ? items.length - 1
            : activeIdx - 1;
      items[nextIdx]?.focus();
    }
  }

  const showCustomRow = currentQ.type === "single" || currentQ.type === "multi";
  const customIndex = currentOptions.length + 1;
  const customSelected = currentQ.type === "single" ? entry.customActive : entry.text.trim().length > 0;
  optionRefs.current = [];

  return (
    <section
      ref={sectionRef}
      tabIndex={dock ? -1 : undefined}
      role={dock ? "dialog" : undefined}
      aria-label={assistantText.assistantQuestion}
      data-chat-question-card={card.id}
      onKeyDown={handleKeyDown}
      className={cn(
        "rounded-dialog border border-border bg-card outline-none",
        dock && "shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200",
      )}
    >
      {(dock || total > 1) && (
        <div className="flex h-10 items-center gap-2.5 border-b border-border-subtle pr-2 pl-4">
          {total > 1 ? (
            <span className="inline-flex items-center gap-1.5" data-question-progress="">
              {card.questions.map((q, idx) => (
                <span
                  key={q.id}
                  aria-hidden
                  className={cn(
                    "h-0.5 w-3.5 rounded-full transition-colors",
                    idx <= safeStep ? "bg-foreground" : "bg-border",
                  )}
                />
              ))}
              <span className="ml-0.5 text-xs text-muted-foreground tabular">
                {safeStep + 1} / {total}
              </span>
            </span>
          ) : (
            <span className="inline-flex items-center gap-2 text-[13px] font-medium text-foreground">
              <span
                aria-hidden
                className="size-2 shrink-0 animate-pulse rounded-full border-[1.5px] border-foreground"
              />
              <span>{assistantText.waitingForYourAnswer}</span>
            </span>
          )}
          <span className="flex-1" />
          {dock && onCollapsedChange && (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={assistantText.collapse}
              title={assistantText.collapseTip}
              onClick={() => {
                clearAutoAdvance();
                onCollapsedChange(true);
              }}
              className="size-7 text-muted-foreground hover:text-foreground"
            >
              <ChevronDown className="size-4" aria-hidden />
            </Button>
          )}
        </div>
      )}

      <div className="px-3 pt-3 pb-1">
        <div className="flex items-baseline gap-2.5 px-1 pb-2">
          <span className="text-sm font-medium text-foreground">{currentQ.question}</span>
          {currentQ.type === "multi" && (
            <span className="shrink-0 text-xs text-faint">{assistantText.multiSelectHint}</span>
          )}
        </div>

        {!card.canAnswer && (
          <p className="px-1 pb-2 text-xs text-muted-foreground">{assistantText.onlyTheOriginalCallerCan}</p>
        )}

        {(currentQ.type === "single" || currentQ.type === "multi") && (
          <div className="flex flex-col gap-0.5">
            {currentOptions.map((opt, idx) => {
              const selected =
                currentQ.type === "single"
                  ? !entry.customActive && entry.optionIDs[0] === opt.id
                  : entry.optionIDs.includes(opt.id);
              return (
                <button
                  key={opt.id}
                  ref={(el) => {
                    optionRefs.current[idx] = el;
                  }}
                  type="button"
                  disabled={!editable || saving}
                  aria-pressed={selected}
                  data-question-option={opt.id}
                  onClick={() => pickPreset(currentQ, opt.id)}
                  className={cn(
                    "flex min-h-[42px] w-full items-center gap-2.5 rounded-lg border px-2.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-60",
                    selected
                      ? "border-muted-foreground bg-muted"
                      : "border-transparent bg-transparent hover:bg-muted/70",
                  )}
                >
                  <span
                    aria-hidden
                    className={cn(
                      "grid size-5 shrink-0 place-items-center rounded-[5px] border text-xs tabular",
                      selected
                        ? "border-primary bg-primary text-primary-foreground"
                        : "border-border bg-transparent text-muted-foreground",
                    )}
                  >
                    {idx + 1}
                  </span>
                  <span className="min-w-0 flex-1 text-sm text-foreground">
                    <span>{opt.label}</span>
                    {opt.description && <span className="ml-2 text-xs text-faint">{opt.description}</span>}
                  </span>
                  {selected && <Check className="size-[15px] shrink-0 text-foreground" aria-hidden />}
                </button>
              );
            })}

            {showCustomRow && (
              <label
                className={cn(
                  "flex min-h-[42px] w-full items-center gap-2.5 rounded-lg border px-2.5 transition-colors",
                  customSelected
                    ? "border-muted-foreground bg-muted"
                    : "border-border-subtle bg-transparent",
                )}
              >
                {customIndex <= 9 && (
                  <span
                    aria-hidden
                    className={cn(
                      "grid size-5 shrink-0 place-items-center rounded-[5px] border text-xs tabular",
                      customSelected
                        ? "border-primary bg-primary text-primary-foreground"
                        : "border-border bg-transparent text-muted-foreground",
                    )}
                  >
                    {customIndex}
                  </span>
                )}
                <input
                  ref={(el) => {
                    customInputRef.current = el;
                    optionRefs.current[currentOptions.length] = el;
                  }}
                  type="text"
                  disabled={!editable || saving}
                  aria-label={assistantText.customAnswer}
                  placeholder={assistantText.otherPlaceholder}
                  value={entry.text}
                  onChange={(e) => updateCustomText(currentQ, e.target.value)}
                  className="h-8 min-w-0 flex-1 border-0 bg-transparent text-sm text-foreground outline-none placeholder:text-faint"
                />
              </label>
            )}
          </div>
        )}

        {currentQ.type === "text" && (
          <div className="px-1">
            <Textarea
              aria-label={currentQ.question}
              placeholder={assistantText.enterAnswerPlaceholder}
              disabled={!editable || saving}
              value={entry.text}
              onChange={(e) => updateCustomText(currentQ, e.target.value)}
              rows={2}
            />
          </div>
        )}

        {currentQ.type === "secret" && (
          <div className="space-y-1.5 px-1">
            <Input
              type="password"
              autoComplete="off"
              spellCheck={false}
              aria-label={currentQ.question}
              disabled={!editable || saving}
              value={entry.text}
              onChange={(e) => updateCustomText(currentQ, e.target.value)}
            />
            {currentQ.target && (
              <p className="text-xs text-muted-foreground">
                {formatMessage(assistantText.secretSavedTo, { provider: currentQ.target.providerID })}
              </p>
            )}
          </div>
        )}

        {error && (
          <p role="alert" className="mt-2 px-1 text-xs text-destructive">
            {error}
          </p>
        )}
      </div>

      {editable && (
        <div className="flex items-center gap-2 px-3 pt-2.5 pb-3 pl-4">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={saving}
            onClick={() => void act("cancel")}
            className="-ml-2 h-[30px] px-2.5 text-[13px] text-muted-foreground hover:text-foreground"
          >
            {assistantText.cancelQuestion}
          </Button>
          <span className="flex-1" />
          {total > 1 && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={safeStep === 0 || saving}
              onClick={goPrev}
              className="h-[30px] rounded-lg px-3 text-[13px]"
            >
              {assistantText.previousQuestion}
            </Button>
          )}
          <Button
            type="button"
            size="sm"
            disabled={!currentAnswered || saving}
            onClick={goNextOrSubmit}
            className="h-[30px] rounded-lg px-3.5 text-[13px]"
          >
            {saving
              ? assistantText.submitting
              : isLastStep
                ? assistantText.submitAnswers
                : assistantText.nextQuestion}
          </Button>
        </div>
      )}
    </section>
  );
}

/** QuestionReceipt renders the in-stream waiting anchor or resolved left-border answer excerpt inside a TurnView. */
export function QuestionReceipt({
  card,
  dockCollapsed = false,
  onExpandDock,
}: {
  card: ChatQuestionCard;
  dockCollapsed?: boolean;
  onExpandDock?: () => void;
}) {
  useLocale();

  if (card.status === "pending") {
    return (
      <div
        data-question-anchor={card.id}
        className="flex h-7 items-center gap-2 text-[13px] text-foreground"
      >
        <span
          aria-hidden
          className="size-2 shrink-0 animate-pulse rounded-full border-[1.5px] border-foreground"
        />
        <span className="min-w-0 flex-1 truncate">{assistantText.waitingForYourAnswer}</span>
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

  if (card.status === "answered") {
    const header =
      card.questions.length === 1
        ? assistantText.answeredOneQuestion
        : formatMessage(assistantText.answeredQuestionsCount, { count: card.questions.length });
    return (
      <div data-question-receipt={card.id} className="space-y-1.5">
        <div className="space-y-0.5 border-l-2 border-border pl-3 text-xs text-muted-foreground">
          <div className="text-xs text-faint">{header}</div>
          {card.questions.map((q) => {
            const ans = card.answers?.find((a) => a.questionID === q.id);
            return (
              <div key={q.id} className="flex gap-3 text-[13px] leading-5">
                <span className="shrink-0 text-faint">{q.header || q.question}</span>
                <span className="min-w-0 flex-1 text-foreground">{formatSavedAnswer(q, ans)}</span>
              </div>
            );
          })}
        </div>
        {card.canResume && card.resumeError && (
          <div className="flex h-[26px] items-center gap-2 text-[13px] text-muted-foreground">
            <Clock className="size-3.5 shrink-0 text-faint" aria-hidden />
            <span>{assistantText.paused}</span>
          </div>
        )}
      </div>
    );
  }

  const label =
    card.status === "canceled"
      ? assistantText.questionCanceled
      : card.status === "superseded"
        ? assistantText.questionSuperseded
        : assistantText.conversationEnded;
  const Icon = card.status === "superseded" ? RotateCw : X;
  return (
    <div
      data-question-receipt={card.id}
      className="flex h-[22px] items-center gap-2 text-[13px] text-faint"
    >
      <Icon className="size-3.5 shrink-0" aria-hidden />
      <span>{label}</span>
    </div>
  );
}

/** useChatQuestions fetches and live-syncs the Chat session's question cards. */
export function useChatQuestions(sessionID?: string) {
  const queryClient = useQueryClient();
  const query = useQuery({
    queryKey: ["chat-questions", sessionID],
    enabled: Boolean(sessionID),
    queryFn: () =>
      unwrap<Schemas["http.ChatQuestionsResp"]>(
        client.GET("/api/v1/chat/sessions/{sessionID}/questions", {
          params: { path: { sessionID: sessionID! } },
        }),
      ),
    refetchInterval: (q) => (q.state.data?.items?.some((item) => item.status === "pending") ? 2000 : false),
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
        if (sessionID && event.source === `/chat/sessions/${sessionID}` && event.type === "message.updated") {
          void query.refetch();
        }
      },
      [sessionID, query.refetch],
    ),
    () => {
      if (sessionID) void query.refetch();
    },
  );

  return {
    ...query,
    items: query.data?.items ?? [],
    refresh,
  };
}

export function ChatQuestions({ sessionID }: { sessionID: string }) {
  const questions = useChatQuestions(sessionID);
  if (questions.error) return <LoadError resource="questions" error={questions.error} onRetry={() => void questions.refetch()} />;
  return (
    <div className="space-y-3">
      {questions.items.map((card) => (
        <QuestionCard key={card.id} card={card} onChanged={questions.refresh} />
      ))}
    </div>
  );
}
