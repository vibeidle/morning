import { useQuery } from "@tanstack/react-query";
import { Calendar, ChevronLeft, ChevronRight, X } from "lucide-react";
import { useMemo, useState } from "react";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, unwrap, type Schemas } from "@/lib/api";
import { cn, parseTime } from "@/lib/utils";
import { chatText } from "@/locales/chat";
import { getLocale } from "@/locales/locale-state";
import { useLocale } from "@/locales/runtime";

type EstimateResp = Schemas["http.MessageEstimateResp"];

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function formatYMD(year: number, monthIndex: number, day: number): string {
  return `${year}-${pad2(monthIndex + 1)}-${pad2(day)}`;
}

function addDaysYMD(ymd: string, delta: number): string {
  const [y, m, d] = ymd.split("-").map(Number);
  const dt = new Date(y, m - 1, d + delta);
  return formatYMD(dt.getFullYear(), dt.getMonth(), dt.getDate());
}

function todayYMD(): string {
  const now = new Date();
  return formatYMD(now.getFullYear(), now.getMonth(), now.getDate());
}

function monthBounds(year: number, monthIndex: number): { start: string; end: string } {
  const next = new Date(year, monthIndex + 1, 1);
  return {
    start: formatYMD(year, monthIndex, 1),
    end: formatYMD(next.getFullYear(), next.getMonth(), 1),
  };
}

function bucketDayKey(raw: string): string {
  const dt = parseTime(raw);
  if (!dt) return raw.slice(0, 10);
  return formatYMD(dt.getFullYear(), dt.getMonth(), dt.getDate());
}

export type DateJumpPopoverProps = {
  channelID: string;
  sessionID: string;
  activeDate?: string;
  activeStart?: string;
  activeEnd?: string;
  onJumpDate: (date: string) => void;
  onSelectRange: (start: string, endExclusive: string) => void;
  onClear: () => void;
  alwaysShowLabel?: boolean;
};

/**
 * DateJumpPopover renders a 280px monthly calendar with activity dots from
 * GET .../messages/estimate (falling back silently with zero errors when undeclared and unbacked).
 */
export function DateJumpPopover({
  channelID,
  sessionID,
  activeDate,
  activeStart,
  activeEnd,
  onJumpDate,
  onSelectRange,
  onClear,
  alwaysShowLabel = false,
}: DateJumpPopoverProps) {
  useLocale();
  const [open, setOpen] = useState(false);
  const [mode, setMode] = useState<"jump" | "range">(activeStart || activeEnd ? "range" : "jump");
  const initialRef = activeDate ?? activeStart?.slice(0, 10) ?? todayYMD();
  const [cursor, setCursor] = useState(() => {
    const [y, m] = initialRef.split("-").map(Number);
    return { year: y || new Date().getFullYear(), month: (m || new Date().getMonth() + 1) - 1 };
  });
  const [rangeAnchor, setRangeAnchor] = useState<string>();

  const { start, end } = useMemo(() => monthBounds(cursor.year, cursor.month), [cursor.year, cursor.month]);

  const estimate = useQuery({
    queryKey: ["message-estimate", channelID, sessionID, start, end],
    enabled: open && Boolean(channelID && sessionID),
    staleTime: 60_000,
    retry: false,
    queryFn: () =>
      unwrap<EstimateResp>(
        client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages/estimate", {
          params: { path: { channelID, sessionID }, query: { start, end, g: "day" } },
        }),
      ),
  });

  const activeDays = useMemo(() => {
    const set = new Set<string>();
    for (const item of estimate.data?.items ?? []) {
      if ((item.messages ?? 0) > 0 && item.start) {
        set.add(bucketDayKey(item.start));
      }
    }
    return set;
  }, [estimate.data]);

  const today = todayYMD();
  const firstOfMonth = new Date(cursor.year, cursor.month, 1);
  const leadingBlanks = firstOfMonth.getDay();
  const daysInMonth = new Date(cursor.year, cursor.month + 1, 0).getDate();
  const locale = getLocale() === "zh-Hans" ? "zh-CN" : "en-US";
  const monthLabel = firstOfMonth.toLocaleDateString(locale, { year: "numeric", month: "long" });
  const weekdays = useMemo(() => {
    const base = new Date(2026, 10, 1);
    return Array.from({ length: 7 }, (_, i) => {
      const dt = new Date(base.getFullYear(), base.getMonth(), base.getDate() + i);
      return dt.toLocaleDateString(locale, { weekday: "narrow" });
    });
  }, [locale]);

  const hasActive = Boolean(activeDate || activeStart || activeEnd);
  const triggerText = activeDate
    ? activeDate
    : activeStart && activeEnd
      ? `${activeStart.slice(0, 10)} – ${addDaysYMD(activeEnd.slice(0, 10), -1)}`
      : activeStart
        ? `${activeStart.slice(0, 10)}…`
        : chatText.date;

  const shiftMonth = (delta: number) => {
    setCursor((prev) => {
      const dt = new Date(prev.year, prev.month + delta, 1);
      return { year: dt.getFullYear(), month: dt.getMonth() };
    });
  };

  const handleDayClick = (ymd: string) => {
    if (mode === "jump") {
      onJumpDate(ymd);
      setOpen(false);
      return;
    }
    if (!rangeAnchor) {
      setRangeAnchor(ymd);
      return;
    }
    const [d1, d2] = rangeAnchor <= ymd ? [rangeAnchor, ymd] : [ymd, rangeAnchor];
    setRangeAnchor(undefined);
    onSelectRange(d1, addDaysYMD(d2, 1));
    setOpen(false);
  };

  return (
    <div className="inline-flex items-center gap-0.5">
      <Popover open={open} onOpenChange={(next) => { setOpen(next); if (!next) setRangeAnchor(undefined); }}>
        <PopoverTrigger asChild>
          <Button
            type="button"
            variant={hasActive ? "secondary" : "ghost"}
            size="sm"
            aria-label={chatText.date}
            className="app-no-drag h-7 gap-1 px-2 text-xs whitespace-nowrap"
          >
            <Calendar className="size-3.5 shrink-0" aria-hidden />
            <span className={cn("tabular", !alwaysShowLabel && "hidden sm:inline")}>{triggerText}</span>
          </Button>
        </PopoverTrigger>
        <PopoverContent align="end" className="w-[280px] p-3">
          <div className="mb-2.5 flex items-center gap-1 rounded-control bg-muted p-0.5">
            <button
              type="button"
              aria-pressed={mode === "jump"}
              onClick={() => { setMode("jump"); setRangeAnchor(undefined); }}
              className={cn(
                "h-6 flex-1 rounded-[4px] text-xs font-medium transition-colors",
                mode === "jump" ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
              )}
            >
              {chatText.jumpToDate}
            </button>
            <button
              type="button"
              aria-pressed={mode === "range"}
              onClick={() => { setMode("range"); setRangeAnchor(undefined); }}
              className={cn(
                "h-6 flex-1 rounded-[4px] text-xs font-medium transition-colors",
                mode === "range" ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
              )}
            >
              {chatText.dateRange}
            </button>
          </div>

          <div className="mb-2 flex items-center justify-between">
            <Button type="button" variant="ghost" size="icon-sm" aria-label={chatText.previousMonth} onClick={() => shiftMonth(-1)}>
              <ChevronLeft className="size-3.5" aria-hidden />
            </Button>
            <span className="text-xs font-medium text-foreground">{monthLabel}</span>
            <Button type="button" variant="ghost" size="icon-sm" aria-label={chatText.nextMonth} onClick={() => shiftMonth(1)}>
              <ChevronRight className="size-3.5" aria-hidden />
            </Button>
          </div>

          {mode === "range" && (
            <p className="mb-2 text-[11px] text-muted-foreground">
              {rangeAnchor ? `${rangeAnchor} → ${chatText.selectEndDate}` : chatText.selectStartDate}
            </p>
          )}

          <div className="grid grid-cols-7 gap-0.5 text-center text-[11px] text-faint">
            {weekdays.map((day, idx) => (
              <span key={idx} className="py-1 font-medium">{day}</span>
            ))}
          </div>

          <div className="grid grid-cols-7 gap-0.5">
            {Array.from({ length: leadingBlanks }, (_, i) => (
              <span key={`blank-${i}`} />
            ))}
            {Array.from({ length: daysInMonth }, (_, i) => {
              const day = i + 1;
              const ymd = formatYMD(cursor.year, cursor.month, day);
              const future = ymd > today;
              const hasDot = activeDays.has(ymd);
              const selected = ymd === activeDate || ymd === rangeAnchor || (activeStart && activeEnd && ymd >= activeStart.slice(0, 10) && ymd < activeEnd.slice(0, 10));
              return (
                <button
                  key={ymd}
                  type="button"
                  disabled={future}
                  data-date={ymd}
                  data-has-messages={hasDot ? "true" : undefined}
                  aria-label={ymd}
                  aria-pressed={Boolean(selected)}
                  onClick={() => handleDayClick(ymd)}
                  className={cn(
                    "relative flex h-8 flex-col items-center justify-center rounded-control text-xs tabular transition-colors",
                    selected ? "bg-primary font-medium text-primary-foreground" : "text-foreground hover:bg-hover",
                    future && "cursor-not-allowed opacity-35 hover:bg-transparent",
                  )}
                >
                  <span>{day}</span>
                  {hasDot && (
                    <span
                      aria-hidden
                      className={cn(
                        "mt-0.5 size-1 rounded-pill",
                        selected ? "bg-primary-foreground" : "bg-primary",
                      )}
                    />
                  )}
                </button>
              );
            })}
          </div>

          {hasActive && (
            <div className="mt-2.5 flex justify-end border-t pt-2">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => {
                  onClear();
                  setOpen(false);
                }}
              >
                {chatText.clearDateFilter}
              </Button>
            </div>
          )}
        </PopoverContent>
      </Popover>
      {hasActive && (
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={chatText.clearDateFilter}
          onClick={onClear}
          className="app-no-drag size-6 text-muted-foreground hover:text-foreground"
        >
          <X className="size-3" aria-hidden />
        </Button>
      )}
    </div>
  );
}
