import { getMorningBridge } from "./dom";

const EN_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"] as const;

const pad = (n: number): string => String(n).padStart(2, "0");

/** Resolves the active locale from explicit override, window.morning.context.locale, or navigator.language. */
export function resolveKitLocale(explicit?: string): string {
  const trimmed = explicit?.trim();
  if (trimmed) return trimmed;
  const hostLocale = getMorningBridge()?.context?.locale?.trim();
  if (hostLocale) return hostLocale;
  return typeof navigator !== "undefined" && navigator.language ? navigator.language : "en";
}

/** Subscribes to window.morning.onContext and invokes onChange whenever ctx.locale changes. */
export function watchHostLocale(onChange: (locale: string | undefined) => void): () => void {
  const bridge = getMorningBridge();
  if (!bridge || typeof bridge.onContext !== "function") {
    onChange(undefined);
    return () => {};
  }
  let current = bridge.context?.locale;
  onChange(current);
  return bridge.onContext((ctx) => {
    if (ctx.locale !== current) {
      current = ctx.locale;
      onChange(current);
    }
  });
}

function isChineseLocale(locale: string): boolean {
  return /^zh\b/i.test(locale.trim());
}

/** Parses an ISO/RFC3339 string or epoch millisecond value, returning undefined for missing or zero timestamps. */
export function parseKitTime(value: string | number | undefined): Date | undefined {
  if (value === undefined || value === null || value === "") return undefined;
  let d: Date;
  if (typeof value === "number") {
    if (!Number.isFinite(value)) return undefined;
    d = new Date(value);
  } else {
    const trimmed = value.trim();
    if (!trimmed) return undefined;
    d = /^-?\d+$/.test(trimmed) ? new Date(Number(trimmed)) : new Date(trimmed);
  }
  if (Number.isNaN(d.getTime()) || d.getFullYear() <= 1) return undefined;
  return d;
}

/** Formats an exact local YYYY-MM-DD HH:MM:SS timestamp for <time title="..."> tooltips. */
export function formatExactLocalTime(date: Date): string {
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

/** Formats a timestamp in relative, datetime, date, time, or day mode matching Morning host conventions. */
export function formatTime(
  value: string | number | undefined,
  options?: { mode?: MkTimeMode; locale?: string; seconds?: boolean; now?: Date },
): string {
  const d = parseKitTime(value);
  if (!d) return "";
  const mode: MkTimeMode = options?.mode ?? "relative";
  const hhmm = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  const timeStr = options?.seconds ? `${hhmm}:${pad(d.getSeconds())}` : hhmm;
  const isoDate = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;

  if (mode === "datetime") return `${isoDate} ${timeStr}`;
  if (mode === "date") return isoDate;
  if (mode === "time") return timeStr;

  const now = options?.now ?? new Date();
  const zh = isChineseLocale(resolveKitLocale(options?.locale));
  const suffix = mode === "day" ? "" : ` ${timeStr}`;
  if (d.toDateString() === now.toDateString()) return `${zh ? "今天" : "Today"}${suffix}`;
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  if (d.toDateString() === yesterday.toDateString()) return `${zh ? "昨天" : "Yesterday"}${suffix}`;
  if (d.getFullYear() === now.getFullYear()) {
    return zh ? `${d.getMonth() + 1}月${d.getDate()}日` : `${d.getDate()} ${EN_MONTHS[d.getMonth()]}`;
  }
  return zh
    ? `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日`
    : `${d.getDate()} ${EN_MONTHS[d.getMonth()]} ${d.getFullYear()}`;
}
