import type { FieldInfo } from "@/lib/workspace-rows";
import { addDaysToDayKey, diffDayKeys, formatDayKey, parseDayKey, shiftDateValueByDays, weekStartDayKey } from "./calendar-layout";

export type GanttScale = "day" | "week" | "month" | "quarter" | "year";
export type GanttRowMode = "all_rows" | "visible_horizon";

export interface GanttScaleConfig {
  scale: GanttScale;
  pxPerDay: number;
  halfSpanDays: number;
}

export const GANTT_SCALE_CONFIGS: Record<GanttScale, GanttScaleConfig> = {
  day: { scale: "day", pxPerDay: 40, halfSpanDays: 90 },
  week: { scale: "week", pxPerDay: 18, halfSpanDays: 180 },
  month: { scale: "month", pxPerDay: 6, halfSpanDays: 365 },
  quarter: { scale: "quarter", pxPerDay: 2.5, halfSpanDays: 730 },
  year: { scale: "year", pxPerDay: 1, halfSpanDays: 1825 },
};

export interface GanttTick {
  key: string;
  label: string;
  startDay: string;
  endDay: string;
  left: number;
  width: number;
  isWeekend?: boolean;
}

export interface GanttTimeline {
  scale: GanttScale;
  originDay: string;
  endDay: string;
  totalDays: number;
  pxPerDay: number;
  totalWidth: number;
  upperTicks: GanttTick[];
  lowerTicks: GanttTick[];
}

export type GanttBarGeometry =
  | { kind: "unscheduled" }
  | {
      kind: "bar" | "milestone";
      startDay: string;
      endDay: string;
      left: number;
      width: number;
    };

export function dayToX(dayKey: string, originDay: string, pxPerDay: number): number {
  return diffDayKeys(originDay, dayKey) * pxPerDay;
}

export function xToDay(x: number, originDay: string, pxPerDay: number): string {
  return addDaysToDayKey(originDay, Math.floor(x / pxPerDay));
}

export function deltaXToDays(deltaX: number, pxPerDay: number): number {
  if (pxPerDay <= 0) return 0;
  return Math.round(deltaX / pxPerDay);
}

function monthStart(year: number, month: number): string {
  return formatDayKey(year, month, 1);
}

function nextMonthStart(year: number, month: number): { year: number; month: number } {
  return month === 12 ? { year: year + 1, month: 1 } : { year, month: month + 1 };
}

function buildMonthTicks(originDay: string, endDay: string, pxPerDay: number, locale: string, includeYear: boolean): GanttTick[] {
  const start = parseDayKey(originDay);
  if (!start) return [];
  const fmt = new Intl.DateTimeFormat(locale, {
    ...(includeYear ? { year: "numeric" } : {}),
    month: "short",
    timeZone: "UTC",
  });
  const ticks: GanttTick[] = [];
  let y = start.year;
  let m = start.month;
  while (true) {
    const cur = monthStart(y, m);
    if (cur >= endDay) break;
    const next = nextMonthStart(y, m);
    const nextDay = monthStart(next.year, next.month);
    const clampedStart = cur < originDay ? originDay : cur;
    const clampedEnd = nextDay > endDay ? endDay : nextDay;
    const left = dayToX(clampedStart, originDay, pxPerDay);
    const width = Math.max(1, diffDayKeys(clampedStart, clampedEnd) * pxPerDay);
    ticks.push({
      key: `m-${y}-${m}`,
      label: fmt.format(new Date(Date.UTC(y, m - 1, 1))),
      startDay: clampedStart,
      endDay: clampedEnd,
      left,
      width,
    });
    y = next.year;
    m = next.month;
  }
  return ticks;
}

function buildYearTicks(originDay: string, endDay: string, pxPerDay: number): GanttTick[] {
  const start = parseDayKey(originDay);
  const end = parseDayKey(endDay);
  if (!start || !end) return [];
  const ticks: GanttTick[] = [];
  for (let y = start.year; y <= end.year; y++) {
    const cur = formatDayKey(y, 1, 1);
    const next = formatDayKey(y + 1, 1, 1);
    if (cur >= endDay) break;
    const clampedStart = cur < originDay ? originDay : cur;
    const clampedEnd = next > endDay ? endDay : next;
    const left = dayToX(clampedStart, originDay, pxPerDay);
    const width = Math.max(1, diffDayKeys(clampedStart, clampedEnd) * pxPerDay);
    ticks.push({
      key: `y-${y}`,
      label: String(y),
      startDay: clampedStart,
      endDay: clampedEnd,
      left,
      width,
    });
  }
  return ticks;
}

function buildQuarterTicks(originDay: string, endDay: string, pxPerDay: number): GanttTick[] {
  const start = parseDayKey(originDay);
  const end = parseDayKey(endDay);
  if (!start || !end) return [];
  const ticks: GanttTick[] = [];
  for (let y = start.year; y <= end.year; y++) {
    for (let q = 0; q < 4; q++) {
      const m = q * 3 + 1;
      const cur = formatDayKey(y, m, 1);
      const next = q === 3 ? formatDayKey(y + 1, 1, 1) : formatDayKey(y, m + 3, 1);
      if (next <= originDay || cur >= endDay) continue;
      const clampedStart = cur < originDay ? originDay : cur;
      const clampedEnd = next > endDay ? endDay : next;
      const left = dayToX(clampedStart, originDay, pxPerDay);
      const width = Math.max(1, diffDayKeys(clampedStart, clampedEnd) * pxPerDay);
      ticks.push({
        key: `q-${y}-${q + 1}`,
        label: `Q${q + 1}`,
        startDay: clampedStart,
        endDay: clampedEnd,
        left,
        width,
      });
    }
  }
  return ticks;
}

function buildWeekTicks(originDay: string, endDay: string, pxPerDay: number, locale: string): GanttTick[] {
  const fmt = new Intl.DateTimeFormat(locale, { month: "short", day: "numeric", timeZone: "UTC" });
  const ticks: GanttTick[] = [];
  let cur = weekStartDayKey(originDay);
  while (cur < endDay) {
    const next = addDaysToDayKey(cur, 7);
    const clampedStart = cur < originDay ? originDay : cur;
    const clampedEnd = next > endDay ? endDay : next;
    const left = dayToX(clampedStart, originDay, pxPerDay);
    const width = Math.max(1, diffDayKeys(clampedStart, clampedEnd) * pxPerDay);
    ticks.push({
      key: `w-${cur}`,
      label: fmt.format(new Date(`${cur}T00:00:00Z`)),
      startDay: clampedStart,
      endDay: clampedEnd,
      left,
      width,
    });
    cur = next;
  }
  return ticks;
}

function buildDayTicks(originDay: string, endDay: string, pxPerDay: number): GanttTick[] {
  const total = diffDayKeys(originDay, endDay);
  const ticks: GanttTick[] = [];
  for (let i = 0; i < total; i++) {
    const day = addDaysToDayKey(originDay, i);
    const dow = new Date(`${day}T00:00:00Z`).getUTCDay();
    ticks.push({
      key: `d-${day}`,
      label: String(Number(day.slice(8, 10))),
      startDay: day,
      endDay: addDaysToDayKey(day, 1),
      left: i * pxPerDay,
      width: pxPerDay,
      isWeekend: dow === 0 || dow === 6,
    });
  }
  return ticks;
}

export function buildGanttTimeline(scale: GanttScale, anchorDay: string, locale: string): GanttTimeline {
  const config = GANTT_SCALE_CONFIGS[scale] ?? GANTT_SCALE_CONFIGS.month;
  const originDay = addDaysToDayKey(anchorDay, -config.halfSpanDays);
  const endDay = addDaysToDayKey(anchorDay, config.halfSpanDays + 1);
  const totalDays = diffDayKeys(originDay, endDay);
  const totalWidth = totalDays * config.pxPerDay;

  let upperTicks: GanttTick[];
  let lowerTicks: GanttTick[];

  switch (scale) {
    case "day":
      upperTicks = buildMonthTicks(originDay, endDay, config.pxPerDay, locale, true);
      lowerTicks = buildDayTicks(originDay, endDay, config.pxPerDay);
      break;
    case "week":
      upperTicks = buildMonthTicks(originDay, endDay, config.pxPerDay, locale, true);
      lowerTicks = buildWeekTicks(originDay, endDay, config.pxPerDay, locale);
      break;
    case "month":
      upperTicks = buildYearTicks(originDay, endDay, config.pxPerDay);
      lowerTicks = buildMonthTicks(originDay, endDay, config.pxPerDay, locale, false);
      break;
    case "quarter":
      upperTicks = buildYearTicks(originDay, endDay, config.pxPerDay);
      lowerTicks = buildQuarterTicks(originDay, endDay, config.pxPerDay);
      break;
    case "year":
      upperTicks = buildYearTicks(originDay, endDay, config.pxPerDay);
      lowerTicks = buildQuarterTicks(originDay, endDay, config.pxPerDay);
      break;
  }

  return {
    scale,
    originDay,
    endDay,
    totalDays,
    pxPerDay: config.pxPerDay,
    totalWidth,
    upperTicks,
    lowerTicks,
  };
}

export interface GanttHorizonChunk {
  fromDay: string;
  toDay: string;
}

function snapHorizonStart(scale: GanttScale, dayKey: string): string {
  const parsed = parseDayKey(dayKey);
  if (!parsed) return dayKey;
  if (scale === "day") return weekStartDayKey(dayKey);
  if (scale === "week") return formatDayKey(parsed.year, parsed.month, 1);
  if (scale === "month") {
    const qMonth = Math.floor((parsed.month - 1) / 3) * 3 + 1;
    return formatDayKey(parsed.year, qMonth, 1);
  }
  return formatDayKey(parsed.year, 1, 1);
}

function snapHorizonEnd(scale: GanttScale, dayKey: string): string {
  const parsed = parseDayKey(dayKey);
  if (!parsed) return dayKey;
  if (scale === "day") {
    const mon = weekStartDayKey(dayKey);
    return mon === dayKey ? dayKey : addDaysToDayKey(mon, 7);
  }
  if (scale === "week") {
    const first = formatDayKey(parsed.year, parsed.month, 1);
    if (first === dayKey) return dayKey;
    const next = nextMonthStart(parsed.year, parsed.month);
    return formatDayKey(next.year, next.month, 1);
  }
  if (scale === "month") {
    const qMonth = Math.floor((parsed.month - 1) / 3) * 3 + 1;
    const qStart = formatDayKey(parsed.year, qMonth, 1);
    if (qStart === dayKey) return dayKey;
    return qMonth === 10 ? formatDayKey(parsed.year + 1, 1, 1) : formatDayKey(parsed.year, qMonth + 3, 1);
  }
  const yStart = formatDayKey(parsed.year, 1, 1);
  return yStart === dayKey ? dayKey : formatDayKey(parsed.year + 1, 1, 1);
}

/**
 * computeGanttHorizonChunk expands the visible viewport by one full viewport width on each side
 * and snaps to coarse calendar boundaries per zoom scale so small horizontal scrolls reuse the same query chunk.
 */
export function computeGanttHorizonChunk(
  scale: GanttScale,
  scrollLeft: number,
  viewportWidth: number,
  originDay: string,
  pxPerDay: number,
): GanttHorizonChunk {
  const safeViewport = viewportWidth > 0 ? viewportWidth : 900;
  const safeScrollLeft = Math.max(0, Number.isFinite(scrollLeft) ? scrollLeft : 0);
  const rawFrom = xToDay(safeScrollLeft - safeViewport, originDay, pxPerDay);
  const rawTo = addDaysToDayKey(xToDay(safeScrollLeft + safeViewport * 2, originDay, pxPerDay), 1);
  return {
    fromDay: snapHorizonStart(scale, rawFrom),
    toDay: snapHorizonEnd(scale, rawTo),
  };
}

export function cullVisibleTicks(
  ticks: readonly GanttTick[],
  scrollLeft: number,
  viewportWidth: number,
  overscanPx = 300,
): GanttTick[] {
  const safeViewport = viewportWidth > 0 ? viewportWidth : 1200;
  const safeScrollLeft = Math.max(0, Number.isFinite(scrollLeft) ? scrollLeft : 0);
  const minX = safeScrollLeft - overscanPx;
  const maxX = safeScrollLeft + safeViewport + overscanPx;
  const out: GanttTick[] = [];
  for (const tick of ticks) {
    if (tick.left + tick.width < minX) continue;
    if (tick.left > maxX) break;
    out.push(tick);
  }
  return out;
}

export function computeGanttBar(
  startDay: string | undefined,
  endDay: string | undefined,
  hasEndField: boolean,
  originDay: string,
  pxPerDay: number,
): GanttBarGeometry {
  if (!startDay && !endDay) {
    return { kind: "unscheduled" };
  }
  const effStart = startDay ?? endDay!;
  const hasSpan = Boolean(hasEndField && startDay && endDay);
  const effEnd = hasSpan && endDay! >= startDay! ? endDay! : effStart;
  const left = dayToX(effStart, originDay, pxPerDay);
  if (!hasSpan) {
    return {
      kind: "milestone",
      startDay: effStart,
      endDay: effStart,
      left,
      width: Math.max(18, pxPerDay),
    };
  }
  const spanDays = Math.max(1, diffDayKeys(effStart, effEnd) + 1);
  return {
    kind: "bar",
    startDay: effStart,
    endDay: effEnd,
    left,
    width: Math.max(18, spanDays * pxPerDay),
  };
}

export function barViewportStatus(
  bar: Extract<GanttBarGeometry, { kind: "bar" | "milestone" }>,
  scrollLeft: number,
  viewportWidth: number,
): "visible" | "left" | "right" {
  if (bar.left + bar.width < scrollLeft) return "left";
  if (bar.left > scrollLeft + viewportWidth) return "right";
  return "visible";
}

export type GanttDragKind = "move" | "resize-start" | "resize-end";

export interface GanttDragPreview {
  startDay: string;
  endDay: string;
  startDeltaDays: number;
  endDeltaDays: number;
}

export function computeGanttDragPreview(
  kind: GanttDragKind,
  origStartDay: string,
  origEndDay: string,
  rawDeltaDays: number,
): GanttDragPreview {
  const safeEnd = origEndDay >= origStartDay ? origEndDay : origStartDay;
  if (kind === "move") {
    return {
      startDay: addDaysToDayKey(origStartDay, rawDeltaDays),
      endDay: addDaysToDayKey(safeEnd, rawDeltaDays),
      startDeltaDays: rawDeltaDays,
      endDeltaDays: rawDeltaDays,
    };
  }
  const spanDays = diffDayKeys(origStartDay, safeEnd);
  if (kind === "resize-start") {
    const clamped = Math.min(rawDeltaDays, spanDays);
    return {
      startDay: addDaysToDayKey(origStartDay, clamped),
      endDay: safeEnd,
      startDeltaDays: clamped,
      endDeltaDays: 0,
    };
  }
  const clamped = Math.max(rawDeltaDays, -spanDays);
  return {
    startDay: origStartDay,
    endDay: addDaysToDayKey(safeEnd, clamped),
    startDeltaDays: 0,
    endDeltaDays: clamped,
  };
}

export function buildGanttPatchValues(options: {
  kind: GanttDragKind;
  preview: GanttDragPreview;
  startField: Pick<FieldInfo, "id" | "kind" | "config">;
  endField?: Pick<FieldInfo, "id" | "kind" | "config">;
  canWriteStart: boolean;
  canWriteEnd: boolean;
  rawStart: unknown;
  rawEnd: unknown;
}): { set: Record<string, unknown>; expect: Record<string, unknown> } {
  const { kind, preview, startField, endField, canWriteStart, canWriteEnd, rawStart, rawEnd } = options;
  const set: Record<string, unknown> = {};
  const expect: Record<string, unknown> = {};

  if ((kind === "move" || kind === "resize-start") && preview.startDeltaDays !== 0 && canWriteStart && rawStart != null) {
    const nextStart = shiftDateValueByDays(rawStart, preview.startDeltaDays, startField);
    if (nextStart) {
      set[startField.id] = nextStart;
      expect[startField.id] = rawStart;
    }
  }
  if ((kind === "move" || kind === "resize-end") && preview.endDeltaDays !== 0 && endField && endField.id !== startField.id && canWriteEnd && rawEnd != null) {
    const nextEnd = shiftDateValueByDays(rawEnd, preview.endDeltaDays, endField);
    if (nextEnd) {
      set[endField.id] = nextEnd;
      expect[endField.id] = rawEnd;
    }
  }

  return { set, expect };
}
