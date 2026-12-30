import { Check, CheckCircle2, HelpCircle, ListChecks } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import type { Poll } from "@/lib/message-payload";
import { cn, formatRelative } from "@/lib/utils";
import { CardFrame, formatCompactCount } from "./card-frame";

/**
 * PollCard displays a read-only single-choice, multiple-choice, or quiz poll without
 * fabricating zero percentages when vote counts are omitted by the channel.
 */
export function PollCard({ poll }: { poll: Poll }) {
  useLocale();
  const knownOptionVotes = poll.options.filter((opt) => opt.votes !== undefined);
  const allOptionsHaveVotes = poll.options.length > 0 && knownOptionVotes.length === poll.options.length;
  const sumVotes = knownOptionVotes.reduce((acc, opt) => acc + (opt.votes ?? 0), 0);
  const denominator =
    poll.totalVoters !== undefined && poll.totalVoters > 0
      ? poll.totalVoters
      : allOptionsHaveVotes
        ? sumVotes
        : 0;
  const hasVoteStats = knownOptionVotes.length > 0 && denominator > 0;

  const metaParts: string[] = [];
  if (poll.quiz) {
    metaParts.push(conversationText.pollQuiz);
  } else if (poll.multiple) {
    metaParts.push(conversationText.pollMultiple);
  } else {
    metaParts.push(conversationText.pollSingle);
  }
  if (poll.anonymous) metaParts.push(conversationText.pollAnonymous);
  if (poll.closed) {
    metaParts.push(conversationText.pollClosed);
  } else if (poll.closesAt) {
    metaParts.push(formatMessage(conversationText.pollClosesAt, { time: formatRelative(poll.closesAt) || poll.closesAt }));
  }

  return (
    <CardFrame size="L">
      <div className="grid gap-3 p-3.5">
        <div className="grid gap-1">
          <span className="text-sm font-medium leading-snug text-foreground wrap-anywhere">{poll.question}</span>
          <span className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
            {poll.quiz ? <HelpCircle className="size-3 shrink-0" aria-hidden /> : <ListChecks className="size-3 shrink-0" aria-hidden />}
            <span>{metaParts.join(" · ")}</span>
          </span>
        </div>

        <ul className="grid gap-2">
          {poll.options.map((option) => {
            const pct =
              hasVoteStats && option.votes !== undefined
                ? Math.min(100, Math.round((option.votes / denominator) * 100))
                : undefined;
            const isCorrect = option.correct === true;
            const isWrongChoice = option.chosen && option.correct === false;

            return (
              <li key={option.id} className="grid gap-1">
                <div className="flex items-center justify-between gap-2 text-xs">
                  <span className="flex min-w-0 items-center gap-2">
                    <span
                      className={cn(
                        "inline-flex size-4 shrink-0 items-center justify-center rounded-full border",
                        isCorrect
                          ? "border-success bg-success-soft text-success"
                          : isWrongChoice
                            ? "border-destructive bg-destructive text-destructive-foreground"
                            : option.chosen
                              ? "border-primary bg-primary text-primary-foreground"
                              : "border-border bg-background",
                        poll.multiple && "rounded-chip",
                      )}
                    >
                      {isCorrect ? (
                        <CheckCircle2 className="size-3" aria-hidden />
                      ) : option.chosen ? (
                        <Check className="size-2.5" aria-hidden />
                      ) : null}
                    </span>
                    <span className={cn("min-w-0 wrap-anywhere", (option.chosen || isCorrect) && "font-medium text-foreground")}>
                      {option.text}
                    </span>
                  </span>

                  {pct !== undefined && (
                    <span className="shrink-0 text-[11px] font-medium text-muted-foreground tabular">
                      {pct}%
                    </span>
                  )}
                </div>

                {pct !== undefined && (
                  <div className="h-1.5 w-full overflow-hidden rounded-pill bg-muted">
                    <div
                      style={{ width: `${pct}%` }}
                      className={cn(
                        "h-full rounded-pill transition-[width]",
                        isCorrect
                          ? "bg-success"
                          : isWrongChoice
                            ? "bg-destructive"
                            : option.chosen
                              ? "bg-primary"
                              : "bg-foreground/35",
                      )}
                    />
                  </div>
                )}
              </li>
            );
          })}
        </ul>

        {poll.explanation && (
          <div className="rounded-control bg-muted/60 px-2.5 py-2 text-xs leading-relaxed text-muted-foreground wrap-anywhere">
            <span className="mr-1.5 font-medium text-foreground">{conversationText.pollExplanation}:</span>
            <span>{poll.explanation}</span>
          </div>
        )}

        <div className="flex items-center justify-between border-t border-border-subtle pt-2 text-[11px] text-muted-foreground">
          <span className="tabular">
            {poll.totalVoters !== undefined
              ? formatMessage(conversationText.pollVoters, { count: formatCompactCount(poll.totalVoters) })
              : ""}
          </span>
          <span>{conversationText.pollReadOnly}</span>
        </div>
      </div>
    </CardFrame>
  );
}
