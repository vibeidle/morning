import { CalendarClock, ChevronDown, ChevronLeft, ChevronRight } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { cn, parseTime } from "@/lib/utils";
import { eventsText } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { getLocale } from "@/locales/locale-state";
import { useLocale } from "@/locales/runtime";
import { pad2 } from "./event-visual";

export type TimePreset = "all" | "15m" | "1h" | "24h" | "today" | "7d";
export type TimeRangeValue = TimePreset | { from: string; to: string };

const PRESETS: readonly TimePreset[] = ["all", "15m", "1h", "24h", "today", "7d"];

function toLocalDayKey(dt: Date): string {
  return `${dt.getFullYear()}-${pad2(dt.getMonth() + 1)}-${pad2(dt.getDate())}`;
}

function toLocalHm(dt: Date): string {
  return `${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`;
}

function parseLocalDateTime(dayKey: string, hm: string): Date | null {
  const dayMatch = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dayKey);
  const timeMatch = /^([01]\d|2[0-3]):([0-5]\d)$/.exec(hm);
  if (!dayMatch || !timeMatch) return null;
  const d = new Date(
    Number(dayMatch[1]),
    Number(dayMatch[2]) - 1,
    Number(dayMatch[3]),
    Number(timeMatch[1]),
    Number(timeMatch[2]),
    0,
    0,
  );
  return Number.isNaN(d.getTime()) ? null : d;
}

export function tidyTimeInput(raw: string): string {
  const trimmed = raw.trim();
  if (/^\d{1,2}:\d{2}$/.test(trimmed)) return trimmed.padStart(5, "0");
  const digits = trimmed.replace(/\D/g, "");
  if (digits.length === 4) return `${digits.slice(0, 2)}:${digits.slice(2)}`;
  if (digits.length === 3) return `0${digits[0]}:${digits.slice(1)}`;
  return trimmed;
}

export function isValidHm(raw: string): boolean {
  return /^([01]\d|2[0-3]):[0-5]\d$/.test(raw);
}

export function formatTimeRangeSummary(value: TimeRangeValue): string {
  if (typeof value === "string") {
    switch (value) {
      case "all":
        return eventsText.presetAll;
      case "15m":
        return eventsText.preset15m;
      case "1h":
        return eventsText.preset1h;
      case "24h":
        return eventsText.preset24h;
      case "today":
        return eventsText.presetToday;
      case "7d":
        return eventsText.preset7d;
    }
  }
  const from = parseTime(value.from);
  const to = parseTime(value.to);
  if (!from || !to) return eventsText.presetAll;
  const fromMd = `${pad2(from.getMonth() + 1)}-${pad2(from.getDate())}`;
  const toMd = `${pad2(to.getMonth() + 1)}-${pad2(to.getDate())}`;
  const fromHm = toLocalHm(from);
  const toHm = toLocalHm(to);
  if (fromMd === toMd) return `${fromMd} ${fromHm} – ${toHm}`;
  return `${fromMd} ${fromHm} – ${toMd} ${toHm}`;
}

/** resolveTimeRangeBounds converts preset or explicit ISO bounds to { from?, to? } query params. */
export function resolveTimeRangeBounds(
  value: TimeRangeValue,
  now = new Date(),
): { from?: string; to?: string } {
  if (typeof value !== "string") {
    return { from: value.from, to: value.to };
  }
  if (value === "all") return {};
  if (value === "today") {
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
    return { from: start.toISOString() };
  }
  const minutes: Record<Exclude<TimePreset, "all" | "today">, number> = {
    "15m": 15,
    "1h": 60,
    "24h": 1440,
    "7d": 10080,
  };
  return { from: new Date(now.getTime() - minutes[value] * 60_000).toISOString() };
}

export function TimeRangePicker({
  value,
  onChange,
  coverageFrom,
  compact = false,
}: {
  value: TimeRangeValue;
  onChange: (next: TimeRangeValue) => void;
  coverageFrom?: string;
  compact?: boolean;
}) {
  useLocale();
  const uid = useId();
  const rootRef = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);

  const buildDraft = (current: TimeRangeValue) => {
    const now = new Date();
    const fromDt =
      typeof current === "string"
        ? new Date(now.getTime() - 30 * 60_000)
        : parseTime(current.from) ?? new Date(now.getTime() - 30 * 60_000);
    const toDt = typeof current === "string" ? now : parseTime(current.to) ?? now;
    return {
      dayA: toLocalDayKey(fromDt),
      dayB: toLocalDayKey(toDt),
      timeA: toLocalHm(fromDt),
      timeB: toLocalHm(toDt),
      viewYear: toDt.getFullYear(),
      viewMonth: toDt.getMonth() + 1,
      selectingEnd: false,
    };
  };

  const [draft, setDraft] = useState(() => buildDraft(value));

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    return () => document.removeEventListener("mousedown", onPointerDown);
  }, [open]);

  const now = new Date();
  const todayKey = toLocalDayKey(now);
  const floorDate = parseTime(coverageFrom);
  const floorKey = floorDate ? toLocalDayKey(floorDate) : "";

  const normalizedA = tidyTimeInput(draft.timeA);
  const normalizedB = tidyTimeInput(draft.timeB);
  const validA = isValidHm(normalizedA);
  const validB = isValidHm(normalizedB);
  const startDt = validA ? parseLocalDateTime(draft.dayA, normalizedA) : null;
  const endDt = validB ? parseLocalDateTime(draft.dayB, normalizedB) : null;
  const ordered = Boolean(startDt && endDt && startDt.getTime() < endDt.getTime());

  const firstWeekday = (new Date(draft.viewYear, draft.viewMonth - 1, 1).getDay() + 6) % 7;
  const daysInMonth = new Date(draft.viewYear, draft.viewMonth, 0).getDate();
  const isCurrentMonthOrFuture =
    draft.viewYear > now.getFullYear() ||
    (draft.viewYear === now.getFullYear() && draft.viewMonth >= now.getMonth() + 1);
  const isFloorMonthOrEarlier = Boolean(
    floorDate &&
      (draft.viewYear < floorDate.getFullYear() ||
        (draft.viewYear === floorDate.getFullYear() && draft.viewMonth <= floorDate.getMonth() + 1)),
  );

  const monthHeading =
    getLocale() === "zh-Hans"
      ? `${draft.viewYear} 年 ${draft.viewMonth} 月`
      : new Date(draft.viewYear, draft.viewMonth - 1, 1).toLocaleDateString("en-US", {
          year: "numeric",
          month: "short",
        });

  const summary = formatTimeRangeSummary(value);

  const applyRange = () => {
    if (!ordered || !startDt || !endDt) return;
    onChange({ from: startDt.toISOString(), to: endDt.toISOString() });
    setOpen(false);
  };

  const shiftMonth = (delta: number) => {
    setDraft((prev) => {
      const next = new Date(prev.viewYear, prev.viewMonth - 1 + delta, 1);
      return { ...prev, viewYear: next.getFullYear(), viewMonth: next.getMonth() + 1 };
    });
  };

  return (
    <div
      ref={rootRef}
      className="relative shrink-0"
      onKeyDown={(e) => {
        if (e.key === "Escape" && open) {
          e.stopPropagation();
          setOpen(false);
        }
        if (e.key === "Enter" && e.target instanceof HTMLInputElement && ordered) {
          e.preventDefault();
          applyRange();
        }
      }}
    >
      <button
        type="button"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={formatMessage(eventsText.timeRangeSummaryAria, { summary })}
        title={compact ? summary : undefined}
        onClick={() => {
          if (!open) setDraft(buildDraft(value));
          setOpen((v) => !v);
        }}
        className={cn(
          "inline-flex h-8 items-center gap-1.5 rounded-control text-[12.5px] whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
          compact
            ? "w-8 justify-center px-0"
            : "w-8 justify-center px-0 @[520px]:w-auto @[520px]:max-w-[230px] @[520px]:justify-start @[520px]:px-2.5",
          value !== "all"
            ? "bg-muted font-medium text-foreground"
            : compact
              ? "text-muted-foreground hover:bg-hover hover:text-foreground"
              : "text-muted-foreground hover:bg-hover hover:text-foreground @[520px]:text-foreground",
        )}
      >
        <CalendarClock className="size-3.5 shrink-0" aria-hidden />
        {!compact && (
          <>
            <span className="hidden min-w-0 truncate tabular @[520px]:inline">{summary}</span>
            <ChevronDown className="hidden size-3.5 shrink-0 text-muted-foreground @[520px]:inline" aria-hidden />
          </>
        )}
      </button>

      {open && (
        <div
          role="dialog"
          aria-label={eventsText.timeRangeAria}
          className={cn(
            "absolute top-[calc(100%+6px)] z-35 grid w-[452px] max-w-[calc(100vw-2rem)] grid-cols-[128px_1fr] rounded-[10px] bg-popover text-popover-foreground shadow-popover",
            compact ? "right-0" : "left-0",
          )}
        >
          <div className="flex flex-col gap-0.5 border-r border-border-subtle p-2">
            {PRESETS.map((preset) => {
              const active = value === preset;
              return (
                <button
                  key={preset}
                  type="button"
                  aria-pressed={active}
                  onClick={() => {
                    onChange(preset);
                    setOpen(false);
                  }}
                  className={cn(
                    "h-[30px] rounded-control px-2.5 text-left text-[12.5px] transition-colors",
                    active ? "bg-selected font-medium text-foreground" : "text-foreground hover:bg-hover",
                  )}
                >
                  {formatTimeRangeSummary(preset)}
                </button>
              );
            })}
          </div>

          <div className="p-3">
            <div className="flex items-center gap-1">
              <button
                type="button"
                aria-label={eventsText.prevMonth}
                disabled={isFloorMonthOrEarlier}
                onClick={() => shiftMonth(-1)}
                className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
              >
                <ChevronLeft className="size-3.5" aria-hidden />
              </button>
              <span className="flex-1 text-center text-[12.5px] font-semibold text-foreground">
                {monthHeading}
              </span>
              <button
                type="button"
                aria-label={eventsText.nextMonth}
                disabled={isCurrentMonthOrFuture}
                onClick={() => shiftMonth(1)}
                className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
              >
                <ChevronRight className="size-3.5" aria-hidden />
              </button>
            </div>

            <div className="my-2.5 grid grid-cols-7 gap-y-0.5 text-center text-xs">
              {eventsText.weekdays.map((day) => (
                <span key={day} className="h-[22px] text-[11px] leading-[22px] text-muted-foreground">
                  {day}
                </span>
              ))}
              {Array.from({ length: daysInMonth }, (_, idx) => {
                const dayNum = idx + 1;
                const key = `${draft.viewYear}-${pad2(draft.viewMonth)}-${pad2(dayNum)}`;
                const disabled = key > todayKey || (Boolean(floorKey) && key < floorKey);
                const isStart = key === draft.dayA;
                const isEnd = key === draft.dayB;
                const isBetween = key > draft.dayA && key < draft.dayB;
                return (
                  <button
                    key={key}
                    type="button"
                    disabled={disabled}
                    aria-label={key}
                    style={idx === 0 ? { gridColumnStart: firstWeekday + 1 } : undefined}
                    onClick={() =>
                      setDraft((prev) =>
                        prev.selectingEnd && key >= prev.dayA
                          ? { ...prev, dayB: key, selectingEnd: false }
                          : { ...prev, dayA: key, dayB: key, selectingEnd: true },
                      )
                    }
                    className={cn(
                      "h-7 text-center tabular transition-colors",
                      disabled && "text-faint opacity-55",
                      !disabled && !isStart && !isEnd && "rounded-control hover:bg-hover",
                      isBetween && "rounded-none bg-selected",
                      (isStart || isEnd) && "bg-primary font-medium text-primary-foreground",
                      isStart && !isEnd && "rounded-l-control rounded-r-none",
                      isEnd && !isStart && "rounded-l-none rounded-r-control",
                      isStart && isEnd && "rounded-control",
                    )}
                  >
                    {dayNum}
                  </button>
                );
              })}
            </div>

            <div className="grid gap-1">
              <div className="grid h-9 grid-cols-[36px_1fr_76px] items-center gap-2 text-[12.5px]">
                <label htmlFor={`${uid}-a`} className="text-muted-foreground">
                  {eventsText.startLabel}
                </label>
                <span className="text-center text-foreground tabular">{draft.dayA}</span>
                <input
                  id={`${uid}-a`}
                  type="text"
                  inputMode="numeric"
                  maxLength={5}
                  autoComplete="off"
                  aria-label={eventsText.startTimeAria}
                  value={draft.timeA}
                  onChange={(e) => setDraft((prev) => ({ ...prev, timeA: e.target.value }))}
                  onBlur={() => setDraft((prev) => ({ ...prev, timeA: tidyTimeInput(prev.timeA) }))}
                  className={cn(
                    "h-[30px] w-full rounded-control bg-background px-2 text-center text-[12.5px] text-foreground tabular outline-none focus:ring-2 focus:ring-ring",
                    validA ? "shadow-[inset_0_0_0_1px_var(--input)]" : "shadow-[inset_0_0_0_1px_var(--destructive)]",
                  )}
                />
              </div>

              <div className="grid h-9 grid-cols-[36px_1fr_76px] items-center gap-2 text-[12.5px]">
                <label htmlFor={`${uid}-b`} className="text-muted-foreground">
                  {eventsText.endLabel}
                </label>
                <span className="text-center text-foreground tabular">{draft.dayB}</span>
                <input
                  id={`${uid}-b`}
                  type="text"
                  inputMode="numeric"
                  maxLength={5}
                  autoComplete="off"
                  aria-label={eventsText.endTimeAria}
                  value={draft.timeB}
                  onChange={(e) => setDraft((prev) => ({ ...prev, timeB: e.target.value }))}
                  onBlur={() => setDraft((prev) => ({ ...prev, timeB: tidyTimeInput(prev.timeB) }))}
                  className={cn(
                    "h-[30px] w-full rounded-control bg-background px-2 text-center text-[12.5px] text-foreground tabular outline-none focus:ring-2 focus:ring-ring",
                    validB && (ordered || !validA)
                      ? "shadow-[inset_0_0_0_1px_var(--input)]"
                      : "shadow-[inset_0_0_0_1px_var(--destructive)]",
                  )}
                />
              </div>
            </div>

            <div className="mt-2.5 flex items-center justify-end gap-1.5">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => {
                  onChange("all");
                  setOpen(false);
                }}
              >
                {eventsText.reset}
              </Button>
              <Button type="button" size="sm" disabled={!ordered} onClick={applyRange}>
                {eventsText.apply}
              </Button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
