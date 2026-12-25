import {
  Bot,
  Cable,
  MessageCircle,
  Puzzle,
  Radio,
  Send,
  Users,
  Zap,
} from "lucide-react";
import { useRef, useState } from "react";
import { createPortal } from "react-dom";
import type { EventLogSummary } from "@/lib/api";
import {
  eventVisualKind,
  packDotMatrix,
  type DotState,
  type EventVisualKind,
  type OutcomeDotItem,
} from "@/lib/event-policy";
import { cn, parseTime } from "@/lib/utils";
import { eventDisplayLabel, eventsText } from "@/locales/events";

const VISUAL_COLOR_CLASS: Readonly<Record<EventVisualKind, string>> = {
  message: "text-event-message",
  people: "text-event-people",
  channel: "text-event-channel",
  run: "text-event-run",
  outbox: "text-event-outbox",
  bot: "text-event-bot",
  custom: "text-event-custom",
};

/**
 * EventIcon renders a pure 16px colored wireframe icon with no background box or border (SPEC §6.2).
 */
export function EventIcon({
  type,
  size = 16,
  className,
}: {
  type: string;
  size?: number;
  className?: string;
}) {
  const kind = eventVisualKind(type);
  const colorClass = VISUAL_COLOR_CLASS[kind];
  const Icon =
    kind === "message"
      ? MessageCircle
      : kind === "people"
        ? Users
        : kind === "channel"
          ? Cable
          : kind === "run"
            ? Zap
            : kind === "outbox"
              ? Send
              : kind === "bot"
                ? Bot
                : type.startsWith("plugin.")
                  ? Puzzle
                  : Radio;

  return (
    <Icon
      aria-hidden
      style={{ width: size, height: size }}
      className={cn("shrink-0", colorClass, className)}
    />
  );
}

export function dotColorClass(state: DotState, compact = true): string {
  switch (state) {
    case "ok":
      return "bg-success";
    case "bad":
      return "bg-destructive";
    case "warn":
      return "bg-warning";
    case "run":
      return compact
        ? "bg-running shadow-[0_0_0_1px_color-mix(in_srgb,var(--running)_35%,transparent)] event-dot-running"
        : "bg-running shadow-[0_0_0_2px_color-mix(in_srgb,var(--running)_25%,transparent)] event-dot-running";
    case "merged":
      return compact
        ? "bg-transparent shadow-[inset_0_0_0_1.25px_var(--faint)]"
        : "bg-transparent shadow-[inset_0_0_0_1.5px_var(--faint)]";
  }
}

export function automationDotState(status: string): { state: DotState; detail: string } {
  switch (status) {
    case "succeeded":
    case "ok":
    case "done":
      return { state: "ok", detail: eventsText.dotOk };
    case "running":
    case "claimed":
    case "queued":
    case "pending":
    case "assigned":
      return { state: "run", detail: eventsText.dotRun };
    case "retrying":
      return { state: "run", detail: eventsText.dotRetrying };
    case "deferred":
      return { state: "run", detail: eventsText.dotDeferred };
    case "failed":
    case "run_failed":
    case "not_admitted":
    case "rejected":
    case "error":
    case "partial":
    case "interrupted":
    case "evicted":
      return { state: "bad", detail: eventsText.dotBad };
    case "coalesced":
    case "merged":
      return { state: "merged", detail: eventsText.dotMerged };
    case "skipped":
    case "canceled":
    default:
      return { state: "merged", detail: eventsText.dotSkipped };
  }
}

export function automationDotsOf(row: Pick<EventLogSummary, "automations">): OutcomeDotItem[] {
  return (row.automations ?? []).map((item) => {
    const mapped = automationDotState(item.status);
    return {
      id: item.automationID,
      name: item.name || item.automationID,
      state: mapped.state,
      detail: mapped.detail,
    };
  });
}

export function webhookDotsOf(row: Pick<EventLogSummary, "webhooks">): OutcomeDotItem[] {
  return (row.webhooks ?? []).map((item) => {
    const name = item.name || item.webhookID;
    if (item.possiblyDropped) {
      return {
        id: `${item.webhookID}:drop`,
        name,
        state: "warn",
        detail: eventsText.dotPossiblyDropped,
      };
    }
    if (item.status === "running" || item.status === "pending" || item.status === "delivering") {
      return {
        id: item.webhookID,
        name,
        state: "run",
        detail: eventsText.dotDelivering,
      };
    }
    if (item.status === "failed") {
      if (item.statusCode && item.statusCode > 0) {
        const detail =
          item.statusCode >= 200 && item.statusCode < 300
            ? `${item.statusCode} · ${eventsText.dotBad}`
            : String(item.statusCode);
        return {
          id: item.webhookID,
          name,
          state: "bad",
          detail,
        };
      }
      return {
        id: item.webhookID,
        name,
        state: "warn",
        detail: eventsText.dotWarn,
      };
    }
    if (item.status === "succeeded" || (item.statusCode && item.statusCode >= 200 && item.statusCode < 300)) {
      return {
        id: item.webhookID,
        name,
        state: "ok",
        detail: String(item.statusCode || 200),
      };
    }
    if (item.statusCode && item.statusCode > 0) {
      return {
        id: item.webhookID,
        name,
        state: "bad",
        detail: String(item.statusCode),
      };
    }
    return {
      id: item.webhookID,
      name,
      state: "warn",
      detail: eventsText.dotWarn,
    };
  });
}

/**
 * OutcomeDotMatrix renders the 6px 3x3 micro-dot matrix (max 22px tall) with portal hover breakdown tooltip
 * that flips upward automatically when near the bottom of the viewport.
 */
export function OutcomeDotMatrix({
  dots,
  onClick,
  testId,
}: {
  dots: readonly OutcomeDotItem[];
  onClick?: () => void;
  testId?: string;
}) {
  const triggerRef = useRef<HTMLSpanElement>(null);
  const [tooltipPos, setTooltipPos] = useState<{ left: number; top: number; placeAbove: boolean } | null>(null);

  if (dots.length === 0) {
    return (
      <span className="flex h-6 items-center text-faint" aria-hidden="true">
        —
      </span>
    );
  }

  const packed = packDotMatrix(dots);
  const gridColsClass =
    packed.cols === 1
      ? "grid-cols-[6px]"
      : packed.cols === 2
        ? "grid-cols-[repeat(2,6px)]"
        : "grid-cols-[repeat(3,6px)]";

  const showTooltip = () => {
    const el = triggerRef.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    const estimatedHeight = Math.min(320, 20 + packed.all.length * 22);
    const placeAbove =
      typeof window !== "undefined" &&
      rect.bottom + 6 + estimatedHeight > window.innerHeight - 12 &&
      rect.top > estimatedHeight + 12;
    const left =
      typeof window !== "undefined"
        ? Math.min(Math.max(8, rect.left), Math.max(8, window.innerWidth - 310))
        : rect.left;
    setTooltipPos({
      left,
      top: placeAbove ? rect.top - 4 : rect.bottom + 4,
      placeAbove,
    });
  };

  return (
    <span
      ref={triggerRef}
      data-testid={testId}
      className={cn(
        "relative -ml-1 inline-flex h-6 w-fit items-center rounded-[5px] px-1 transition-colors hover:bg-active",
        packed.overflow > 0 && "pr-3",
      )}
      onMouseEnter={showTooltip}
      onMouseLeave={() => setTooltipPos(null)}
      onClick={(e) => {
        if (onClick) {
          e.stopPropagation();
          onClick();
        }
      }}
    >
      <span className={cn("grid items-center gap-[2px]", gridColsClass)}>
        {packed.visible.map((dot, idx) => (
          <span
            key={`${dot.id}:${idx}`}
            data-dot-state={dot.state}
            className={cn("relative block size-[6px] shrink-0 rounded-full transition-colors", dotColorClass(dot.state, true))}
          />
        ))}
        {packed.overflow > 0 && (
          <span className="h-[6px] w-0 text-[9px] font-semibold leading-[6px] tracking-[-0.02em] text-muted-foreground tabular whitespace-nowrap">
            +{packed.overflow}
          </span>
        )}
      </span>
      {tooltipPos &&
        typeof document !== "undefined" &&
        createPortal(
          <div
            role="tooltip"
            style={{
              left: tooltipPos.left,
              top: tooltipPos.top,
              transform: tooltipPos.placeAbove ? "translateY(-100%)" : undefined,
            }}
            className="pointer-events-none fixed z-50 grid min-w-[168px] max-w-[300px] gap-1.5 rounded-card bg-popover px-2.5 py-2 text-xs text-popover-foreground shadow-popover"
          >
            {packed.all.map((dot, idx) => (
              <div key={`${dot.id}:tip:${idx}`} className="flex min-w-0 items-center gap-2">
                <span className={cn("relative size-[7px] shrink-0 rounded-full", dotColorClass(dot.state, false))} />
                <span className="min-w-0 flex-1 truncate text-foreground">{dot.name}</span>
                <span className="shrink-0 whitespace-nowrap text-muted-foreground tabular">{dot.detail}</span>
              </div>
            ))}
          </div>,
          document.body,
        )}
    </span>
  );
}

export function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

export function formatHms(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  return `${pad2(dt.getHours())}:${pad2(dt.getMinutes())}:${pad2(dt.getSeconds())}`;
}

export function formatHmsMs(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  return `${formatHms(raw)}.${String(dt.getMilliseconds()).padStart(3, "0")}`;
}

export function formatMd(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  return `${pad2(dt.getMonth() + 1)}-${pad2(dt.getDate())}`;
}

export function formatMdHm(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  return `${formatMd(raw)} ${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`;
}

export function formatDayHeading(raw?: string, now = new Date()): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  const sameDay = (a: Date, b: Date) =>
    a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
  if (sameDay(dt, now)) return eventsText.dayToday;
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  if (sameDay(dt, yesterday)) return eventsText.dayYesterday;
  return formatMd(raw);
}

export function formatDropSpan(startedAt?: string, endedAt?: string): string {
  const start = parseTime(startedAt);
  const end = parseTime(endedAt);
  if (!start || !end) return "";
  const startHm = `${pad2(start.getHours())}:${pad2(start.getMinutes())}`;
  const endHm = `${pad2(end.getHours())}:${pad2(end.getMinutes())}`;
  const sameDay =
    start.getFullYear() === end.getFullYear() &&
    start.getMonth() === end.getMonth() &&
    start.getDate() === end.getDate();
  if (sameDay) return `${startHm}–${endHm}`;
  return `${formatMd(startedAt)} ${startHm}–${formatMd(endedAt)} ${endHm}`;
}

export function formatMsDuration(ms?: number): string {
  if (ms === undefined || ms === null || !Number.isFinite(ms)) return "";
  if (ms >= 1000) {
    return `${(ms / 1000).toFixed(ms >= 10000 ? 0 : 1)} s`;
  }
  return `${Math.max(0, Math.round(ms))} ms`;
}

export function eventRowAriaLabel(
  row: EventLogSummary,
  sourceName: string,
  autoDots: readonly OutcomeDotItem[],
  hookDots: readonly OutcomeDotItem[],
): string {
  const describe = (heading: string, dots: readonly OutcomeDotItem[]) =>
    dots.length ? `${heading} ${dots.map((d) => `${d.name}${d.detail}`).join("、")}` : "";
  return [
    formatHms(row.time),
    eventDisplayLabel(row.type),
    sourceName,
    row.senderID && row.senderID !== sourceName ? row.senderID : "",
    describe(eventsText.colAutomation, autoDots),
    describe(eventsText.colWebhook, hookDots),
  ]
    .filter(Boolean)
    .join("，");
}
