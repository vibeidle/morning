import type { FieldInfo } from "@/lib/workspace-rows";

export type CalendarMode = "month" | "week" | "day";

const DAY_MS = 86_400_000;
const DAY_KEY_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
const RFC3339_RE = /^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2}:\d{2})(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$/;

export interface CalendarEventInput {
  rowID: string;
  title: string;
  startDay: string;
  endDay: string;
  rawStart?: unknown;
  rawEnd?: unknown;
  colorClass?: string;
  timeLabel?: string;
}

export interface PackedWeekSegment {
  event: CalendarEventInput;
  colStart: number;
  colEnd: number;
  lane: number;
  continuesLeft: boolean;
  continuesRight: boolean;
}

export interface PackedWeek {
  days: string[];
  visibleSegments: PackedWeekSegment[];
  allSegments: PackedWeekSegment[];
  hiddenCounts: number[];
  eventsByCol: CalendarEventInput[][];
  laneCount: number;
}

export interface CalendarWindow {
  mode: CalendarMode;
  anchorDay: string;
  weeks: string[][];
  days: string[];
  fromDay: string;
  toDay: string;
  fromISO: string;
  toISO: string;
}

export function parseDayKey(day: string): { year: number; month: number; day: number } | undefined {
  const match = DAY_KEY_RE.exec(day);
  if (!match) return undefined;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const d = Number(match[3]);
  const probe = new Date(Date.UTC(year, month - 1, d));
  if (
    probe.getUTCFullYear() !== year
    || probe.getUTCMonth() + 1 !== month
    || probe.getUTCDate() !== d
  ) {
    return undefined;
  }
  return { year, month, day: d };
}

export function formatDayKey(year: number, month: number, day: number): string {
  return `${String(year).padStart(4, "0")}-${String(month).padStart(2, "0")}-${String(day).padStart(2, "0")}`;
}

export function addDaysToDayKey(day: string, deltaDays: number): string {
  const parsed = parseDayKey(day);
  if (!parsed) return day;
  const shifted = new Date(Date.UTC(parsed.year, parsed.month - 1, parsed.day + deltaDays));
  return formatDayKey(shifted.getUTCFullYear(), shifted.getUTCMonth() + 1, shifted.getUTCDate());
}

export function diffDayKeys(fromDay: string, toDay: string): number {
  const a = parseDayKey(fromDay);
  const b = parseDayKey(toDay);
  if (!a || !b) return 0;
  const msA = Date.UTC(a.year, a.month - 1, a.day);
  const msB = Date.UTC(b.year, b.month - 1, b.day);
  return Math.round((msB - msA) / DAY_MS);
}

function zonedDateParts(date: Date, timeZone?: string): { day: string; time: string } {
  const formatter = new Intl.DateTimeFormat("en-US", {
    ...(timeZone ? { timeZone } : {}),
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
  });
  const map = Object.fromEntries(formatter.formatToParts(date).map(({ type, value }) => [type, value]));
  const hour = map.hour === "24" ? "00" : map.hour;
  return {
    day: `${map.year.padStart(4, "0")}-${map.month}-${map.day}`,
    time: `${hour}:${map.minute}:${map.second}`,
  };
}

function resolveZonedInstant(dayKey: string, hms: string, timeZone: string): Date | undefined {
  const target = Date.parse(`${dayKey}T${hms}Z`);
  if (!Number.isFinite(target)) return undefined;
  const candidates = [-DAY_MS, 0, DAY_MS]
    .map(offset => {
      const sample = target + offset;
      const parts = zonedDateParts(new Date(sample), timeZone);
      const sampleLocal = Date.parse(`${parts.day}T${parts.time}Z`);
      return new Date(target + sample - sampleLocal);
    })
    .filter(candidate => {
      if (!Number.isFinite(candidate.getTime())) return false;
      const parts = zonedDateParts(candidate, timeZone);
      return parts.day === dayKey && parts.time === hms;
    })
    .sort((a, b) => a.getTime() - b.getTime());
  if (candidates[0]) return candidates[0];
  const fallbackParts = zonedDateParts(new Date(target), timeZone);
  const approxOffset = target - Date.parse(`${fallbackParts.day}T${fallbackParts.time}Z`);
  const approx = new Date(target + approxOffset);
  return Number.isFinite(approx.getTime()) ? approx : undefined;
}

export function todayDayKey(timeZone?: string, now = new Date()): string {
  return zonedDateParts(now, timeZone).day;
}

export function extractDayKey(rawValue: unknown, field: Pick<FieldInfo, "kind" | "config">): string | undefined {
  if (typeof rawValue !== "string") return undefined;
  const trimmed = rawValue.trim();
  if (!trimmed) return undefined;
  if (field.kind === "date" && !field.config.withTime) {
    const candidate = trimmed.slice(0, 10);
    return parseDayKey(candidate) ? candidate : undefined;
  }
  const parsed = new Date(trimmed);
  if (!Number.isFinite(parsed.getTime())) return undefined;
  return zonedDateParts(parsed, field.config.timezone || undefined).day;
}

export function extractTimeLabel(rawValue: unknown, field: Pick<FieldInfo, "kind" | "config">): string | undefined {
  if (typeof rawValue !== "string") return undefined;
  if (field.kind === "date" && !field.config.withTime) return undefined;
  const parsed = new Date(rawValue);
  if (!Number.isFinite(parsed.getTime())) return undefined;
  return zonedDateParts(parsed, field.config.timezone || undefined).time.slice(0, 5);
}

/**
 * shiftDateValueByDays shifts a stored date or RFC3339 timestamp by deltaDays calendar days
 * while strictly preserving HH:mm:ss(.sss) wall-clock time across month boundaries and DST.
 */
export function shiftDateValueByDays(
  rawValue: unknown,
  deltaDays: number,
  field: Pick<FieldInfo, "kind" | "config">,
): string | undefined {
  if (typeof rawValue !== "string") return undefined;
  const trimmed = rawValue.trim();
  if (!trimmed) return undefined;
  if (deltaDays === 0) return trimmed;

  if (field.kind === "date" && !field.config.withTime) {
    const day = trimmed.slice(0, 10);
    if (!parseDayKey(day)) return undefined;
    return addDaysToDayKey(day, deltaDays);
  }

  const match = RFC3339_RE.exec(trimmed);
  if (!match) {
    const parsed = new Date(trimmed);
    if (!Number.isFinite(parsed.getTime())) return undefined;
    return shiftDateValueByDays(parsed.toISOString(), deltaDays, field);
  }

  const [, rawDay, rawTime, rawFrac = "", rawOffset] = match;
  if (!parseDayKey(rawDay)) return undefined;

  if (field.config.timezone) {
    const instant = new Date(trimmed);
    if (!Number.isFinite(instant.getTime())) return undefined;
    const parts = zonedDateParts(instant, field.config.timezone);
    const shiftedDay = addDaysToDayKey(parts.day, deltaDays);
    const resolved = resolveZonedInstant(shiftedDay, parts.time, field.config.timezone);
    if (!resolved) return undefined;
    const ms = instant.getUTCMilliseconds();
    resolved.setUTCMilliseconds(ms);
    const iso = resolved.toISOString();
    return `${iso.slice(0, 19)}${rawFrac}Z`;
  }

  const shiftedDay = addDaysToDayKey(rawDay, deltaDays);
  return `${shiftedDay}T${rawTime}${rawFrac}${rawOffset}`;
}

function formatOffsetSuffix(offsetMinutesEast: number): string {
  if (offsetMinutesEast === 0) return "Z";
  const sign = offsetMinutesEast > 0 ? "+" : "-";
  const abs = Math.abs(offsetMinutesEast);
  const hh = String(Math.floor(abs / 60)).padStart(2, "0");
  const mm = String(abs % 60).padStart(2, "0");
  return `${sign}${hh}:${mm}`;
}

export function buildScheduledDateValue(
  dayKey: string,
  field: Pick<FieldInfo, "kind" | "config">,
  defaultTime = "09:00:00",
): string {
  if (field.kind === "date" && !field.config.withTime) {
    return dayKey;
  }
  if (field.config.timezone) {
    const resolved = resolveZonedInstant(dayKey, defaultTime, field.config.timezone);
    if (resolved) return resolved.toISOString();
  }
  const parsed = parseDayKey(dayKey);
  if (!parsed) return `${dayKey}T${defaultTime}Z`;
  const [hh, mm, ss] = defaultTime.split(":").map(Number);
  const local = new Date(parsed.year, parsed.month - 1, parsed.day, hh || 0, mm || 0, ss || 0);
  const offsetEast = -local.getTimezoneOffset();
  return `${dayKey}T${defaultTime}${formatOffsetSuffix(offsetEast)}`;
}

export function weekStartDayKey(dayKey: string): string {
  const parsed = parseDayKey(dayKey);
  if (!parsed) return dayKey;
  const dow = new Date(Date.UTC(parsed.year, parsed.month - 1, parsed.day)).getUTCDay();
  const offsetFromMonday = (dow + 6) % 7;
  return addDaysToDayKey(dayKey, -offsetFromMonday);
}

export function computeCalendarWindow(mode: CalendarMode, anchorDay: string): CalendarWindow {
  const safeAnchor = parseDayKey(anchorDay) ? anchorDay : todayDayKey();
  const parsed = parseDayKey(safeAnchor)!;

  let weeks: string[][];
  if (mode === "day") {
    weeks = [[safeAnchor]];
  } else if (mode === "week") {
    const monday = weekStartDayKey(safeAnchor);
    weeks = [Array.from({ length: 7 }, (_, i) => addDaysToDayKey(monday, i))];
  } else {
    const firstOfMonth = formatDayKey(parsed.year, parsed.month, 1);
    const lastDate = new Date(Date.UTC(parsed.year, parsed.month, 0)).getUTCDate();
    const lastOfMonth = formatDayKey(parsed.year, parsed.month, lastDate);
    const gridStart = weekStartDayKey(firstOfMonth);
    const lastWeekStart = weekStartDayKey(lastOfMonth);
    const totalWeeks = Math.floor(diffDayKeys(gridStart, lastWeekStart) / 7) + 1;
    weeks = Array.from({ length: totalWeeks }, (_, w) =>
      Array.from({ length: 7 }, (_, d) => addDaysToDayKey(gridStart, w * 7 + d)),
    );
  }

  const days = weeks.flat();
  const fromDay = days[0];
  const toDay = addDaysToDayKey(days[days.length - 1], 1);
  return {
    mode,
    anchorDay: safeAnchor,
    weeks,
    days,
    fromDay,
    toDay,
    fromISO: `${addDaysToDayKey(fromDay, -1)}T00:00:00Z`,
    toISO: `${addDaysToDayKey(toDay, 1)}T00:00:00Z`,
  };
}

export function shiftCalendarAnchor(mode: CalendarMode, anchorDay: string, delta: -1 | 1): string {
  const parsed = parseDayKey(anchorDay);
  if (!parsed) return anchorDay;
  if (mode === "day") return addDaysToDayKey(anchorDay, delta);
  if (mode === "week") return addDaysToDayKey(anchorDay, delta * 7);
  const targetFirst = new Date(Date.UTC(parsed.year, parsed.month - 1 + delta, 1));
  const lastDayOfTarget = new Date(Date.UTC(targetFirst.getUTCFullYear(), targetFirst.getUTCMonth() + 1, 0)).getUTCDate();
  const clampedDay = Math.min(parsed.day, lastDayOfTarget);
  return formatDayKey(targetFirst.getUTCFullYear(), targetFirst.getUTCMonth() + 1, clampedDay);
}

/**
 * packWeekEvents performs greedy span lane packing for one calendar week row.
 * Multi-day events are clipped to week boundaries, sorted by start column and descending span,
 * and placed into the lowest non-overlapping vertical lane.
 */
export function packWeekEvents(
  weekDays: string[],
  events: readonly CalendarEventInput[],
  maxVisibleLanes = 3,
): PackedWeek {
  const cols = weekDays.length;
  if (cols === 0) {
    return { days: [], visibleSegments: [], allSegments: [], hiddenCounts: [], eventsByCol: [], laneCount: 0 };
  }
  const weekStart = weekDays[0];
  const weekEnd = weekDays[cols - 1];

  type Pending = {
    event: CalendarEventInput;
    colStart: number;
    colEnd: number;
    continuesLeft: boolean;
    continuesRight: boolean;
  };

  const pending: Pending[] = [];
  for (const event of events) {
    const start = event.startDay;
    const end = event.endDay >= event.startDay ? event.endDay : event.startDay;
    if (end < weekStart || start > weekEnd) continue;
    const clampedStart = start < weekStart ? weekStart : start;
    const clampedEnd = end > weekEnd ? weekEnd : end;
    const colStart = Math.max(0, Math.min(cols - 1, diffDayKeys(weekStart, clampedStart)));
    const colEnd = Math.max(colStart, Math.min(cols - 1, diffDayKeys(weekStart, clampedEnd)));
    pending.push({
      event,
      colStart,
      colEnd,
      continuesLeft: start < weekStart,
      continuesRight: end > weekEnd,
    });
  }

  pending.sort((a, b) => {
    if (a.colStart !== b.colStart) return a.colStart - b.colStart;
    const spanA = a.colEnd - a.colStart;
    const spanB = b.colEnd - b.colStart;
    if (spanA !== spanB) return spanB - spanA;
    if (a.event.startDay !== b.event.startDay) return a.event.startDay.localeCompare(b.event.startDay);
    return a.event.rowID.localeCompare(b.event.rowID);
  });

  const laneEnds: number[] = [];
  const allSegments: PackedWeekSegment[] = [];
  const eventsByCol: CalendarEventInput[][] = Array.from({ length: cols }, () => []);

  for (const item of pending) {
    let assignedLane = -1;
    for (let lane = 0; lane < laneEnds.length; lane++) {
      if (laneEnds[lane] < item.colStart) {
        assignedLane = lane;
        break;
      }
    }
    if (assignedLane === -1) {
      assignedLane = laneEnds.length;
      laneEnds.push(item.colEnd);
    } else {
      laneEnds[assignedLane] = item.colEnd;
    }
    allSegments.push({ ...item, lane: assignedLane });
    for (let c = item.colStart; c <= item.colEnd; c++) {
      eventsByCol[c].push(item.event);
    }
  }

  const visibleSegments: PackedWeekSegment[] = [];
  const hiddenCounts = Array.from({ length: cols }, () => 0);

  for (const seg of allSegments) {
    if (seg.lane < maxVisibleLanes) {
      visibleSegments.push(seg);
    } else {
      for (let c = seg.colStart; c <= seg.colEnd; c++) {
        hiddenCounts[c]++;
      }
    }
  }

  return {
    days: weekDays,
    visibleSegments,
    allSegments,
    hiddenCounts,
    eventsByCol,
    laneCount: Math.min(laneEnds.length, maxVisibleLanes),
  };
}
