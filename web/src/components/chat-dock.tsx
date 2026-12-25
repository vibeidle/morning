import { AlertTriangle, Loader2, RotateCw } from "lucide-react";
import { useEffect, useRef, type RefObject } from "react";
import { ChatApprovalCard, type ChatApprovalCardData } from "@/components/chat-approvals";
import { QuestionCard, type ChatQuestionCard } from "@/components/chat-questions";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { useLocale } from "@/locales/runtime";

/** useDockFocusRestore returns focus to the Composer input when the bottom Dock settles and unmounts. */
export function useDockFocusRestore(
  containerRef: RefObject<HTMLElement | null>,
  hasActiveDock: boolean,
  canWrite: boolean,
) {
  const prevRef = useRef(hasActiveDock);
  useEffect(() => {
    const wasActive = prevRef.current;
    prevRef.current = hasActiveDock;
    if (wasActive && !hasActiveDock && canWrite) {
      const active = document.activeElement;
      const focusReleased =
        !active ||
        active === document.body ||
        active === document.documentElement ||
        (active instanceof HTMLElement && Boolean(active.closest("[data-chat-dock]")));
      if (focusReleased) {
        const input = containerRef.current?.querySelector<HTMLElement>("[data-assistant-composer] [data-composer-input]");
        input?.focus();
      }
    }
  }, [containerRef, hasActiveDock, canWrite]);
}

export type ChatDockProps = {
  activeQuestions: readonly ChatQuestionCard[];
  activeApprovals: readonly ChatApprovalCardData[];
  collapsed: boolean;
  onCollapsedChange: (collapsed: boolean) => void;
  onQuestionsChanged: () => void;
  onApprovalsChanged: () => void;
  loadError?: string;
  retryingLoad?: boolean;
  onRetryLoad?: () => void;
  loadingPending?: boolean;
  className?: string;
};

/**
 * ChatDock hosts active blocking question and approval cards at the bottom of the 896px reading column,
 * replacing the Composer until the decision is resolved. Pending/dispatching cards take priority over
 * resume-error recovery bars, and Esc collapse keeps the active card mounted so user drafts persist.
 */
export function ChatDock({
  activeQuestions,
  activeApprovals,
  collapsed,
  onCollapsedChange,
  onQuestionsChanged,
  onApprovalsChanged,
  loadError,
  retryingLoad = false,
  onRetryLoad,
  loadingPending = false,
  className,
}: ChatDockProps) {
  useLocale();
  const primaryApproval =
    activeApprovals.find((c) => c.status === "pending" || c.status === "dispatching") ?? activeApprovals[0];
  const primaryQuestion =
    activeQuestions.find((c) => c.status === "pending") ?? activeQuestions[0];

  const showApprovalFirst =
    Boolean(primaryApproval) &&
    (!primaryQuestion ||
      ((primaryApproval!.status === "pending" || primaryApproval!.status === "dispatching") &&
        primaryQuestion.status !== "pending"));

  if (!primaryApproval && !primaryQuestion) {
    if (loadError) {
      return (
        <div data-chat-dock="" className={cn("shrink-0 bg-background px-4 pt-1 pb-4 sm:px-8", className)}>
          <div className="mx-auto w-full max-w-(--doc-width)">
            <div
              data-dock-load-error=""
              className="flex min-h-[46px] items-center gap-2.5 rounded-dialog border border-border bg-card py-2 pr-2 pl-3.5 shadow-popover motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-1.5 motion-safe:duration-200"
            >
              <AlertTriangle className="size-[15px] shrink-0 text-destructive" aria-hidden />
              <span role="alert" title={loadError} className="min-w-0 flex-1 text-[13px] leading-snug text-foreground">
                {assistantText.pendingLoadFailed}
              </span>
              {onRetryLoad && (
                <Button
                  type="button"
                  size="sm"
                  disabled={retryingLoad}
                  onClick={onRetryLoad}
                  className="h-[30px] shrink-0 gap-1.5 rounded-lg px-3 text-xs"
                >
                  <RotateCw className={cn("size-3.5", retryingLoad && "animate-spin")} aria-hidden />
                  <span>{retryingLoad ? assistantText.retrying : assistantText.retry}</span>
                </Button>
              )}
            </div>
          </div>
        </div>
      );
    }
    if (loadingPending) {
      return (
        <div data-chat-dock="" className={cn("shrink-0 bg-background px-4 pt-1 pb-4 sm:px-8", className)}>
          <div className="mx-auto w-full max-w-(--doc-width)">
            <div
              role="status"
              data-dock-loading=""
              className="flex min-h-[46px] items-center gap-2.5 rounded-dialog border border-border bg-card px-3.5 py-2 text-[13px] text-muted-foreground shadow-popover"
            >
              <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />
              <span>{assistantText.loading}</span>
            </div>
          </div>
        </div>
      );
    }
    return null;
  }

  return (
    <div
      data-chat-dock=""
      className={cn("shrink-0 bg-background px-4 pt-1 pb-4 sm:px-8", className)}
    >
      <div className="mx-auto w-full max-w-(--doc-width)">
        {showApprovalFirst && primaryApproval ? (
          <ChatApprovalCard
            key={primaryApproval.id}
            card={primaryApproval}
            onChanged={onApprovalsChanged}
            dock
            collapsed={collapsed}
            onCollapsedChange={onCollapsedChange}
          />
        ) : primaryQuestion ? (
          <QuestionCard
            key={primaryQuestion.id}
            card={primaryQuestion}
            onChanged={onQuestionsChanged}
            dock
            collapsed={collapsed}
            onCollapsedChange={onCollapsedChange}
          />
        ) : null}
      </div>
    </div>
  );
}
