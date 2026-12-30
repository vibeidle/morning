import { parseFileReference } from "./file-reference";
import { externalHref, externalNavigationHref } from "./url-policy";
import { clsx, type ClassValue } from "clsx";
import { extendTailwindMerge } from "tailwind-merge";
import type { Media } from "./api";
import { shared } from "@/locales/shared";

/** twMerge knows the radius names from app.css, so a caller's rounded-* replaces a component's rounded-control or rounded-chip. */
const twMerge = extendTailwindMerge({ extend: { theme: { radius: ["control", "chip", "card", "dialog", "pill"] } } });

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

const pad = (n: number) => String(n).padStart(2, "0");

/** parseTime returns undefined for missing or zero times ("unknown" in the API contract). */
export function parseTime(value?: string): Date | undefined {
  if (!value) return undefined;
  const d = new Date(value);
  if (Number.isNaN(d.getTime()) || d.getFullYear() <= 1) return undefined;
  return d;
}

/**
 * compareTime orders RFC3339 strings by instant, not text: realtime events keep the source
 * offset while REST responses use server-local offsets. Unknown times sort last.
 */
export function compareTime(a?: string, b?: string): number {
  const x = parseTime(a)?.getTime();
  const y = parseTime(b)?.getTime();
  if (x === undefined) return y === undefined ? 0 : 1;
  if (y === undefined) return -1;
  return x - y;
}

/** formatDateTime keeps the exact local timestamp for schedules and inspection. */
export function formatDateTime(value?: string, withSeconds = false): string {
  const d = parseTime(value);
  if (!d) return "";
  const base = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  return withSeconds ? `${base}:${pad(d.getSeconds())}` : base;
}

/** toLocalInput renders an RFC3339 time for <input type="datetime-local">; unknown is empty. */
export function toLocalInput(value?: string): string {
  const d = parseTime(value);
  if (!d) return "";
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** fromLocalInput converts a local datetime input to RFC3339 with the browser offset. */
export function fromLocalInput(value: string): string {
  if (!value) return "";
  return new Date(value).toISOString();
}

export function formatRelative(value?: string, now = new Date(), words = shared): string {
  const d = parseTime(value);
  if (!d) return "";
  const time = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  if (d.toDateString() === now.toDateString()) return words.relativeToday(time);
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  if (d.toDateString() === yesterday.toDateString()) return words.relativeYesterday(time);
  const month = words.calendarMonth[d.getMonth()];
  return d.getFullYear() === now.getFullYear() ? words.relativeMonthDay(month, d.getDate()) : words.relativeYearDate(d.getFullYear(), month, d.getDate());
}

/** formatCalendarDay formats a timestamp as a date-only day label (e.g. Today, Yesterday, Dec 28). */
export function formatCalendarDay(value?: string, now = new Date(), words = shared): string {
  const d = parseTime(value);
  if (!d) return "";
  if (d.toDateString() === now.toDateString()) return words.relativeToday("").trim();
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  if (d.toDateString() === yesterday.toDateString()) return words.relativeYesterday("").trim();
  const month = words.calendarMonth[d.getMonth()];
  return d.getFullYear() === now.getFullYear() ? words.relativeMonthDay(month, d.getDate()) : words.relativeYearDate(d.getFullYear(), month, d.getDate());
}

export function formatSpan(milliseconds: number, words = shared): string {
  const seconds = Math.floor(milliseconds / 1000);
  if (seconds < 1) return words.durationUnderSecond;
  if (seconds < 60) return words.durationSeconds(seconds);
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return [words.durationMinutes(minutes), seconds % 60 && words.durationSeconds(seconds % 60)].filter(Boolean).join(" ");
  return [words.durationHours(Math.floor(minutes / 60)), minutes % 60 && words.durationMinutes(minutes % 60)].filter(Boolean).join(" ");
}

export function formatDuration(start?: string, end?: string, running = false, now?: number): string {
  const started = parseTime(start);
  const finished = parseTime(end)?.getTime() ?? (running ? (now ?? Date.now()) : undefined);
  return started && finished !== undefined ? formatSpan(Math.max(0, finished - started.getTime())) : "";
}

export function formatBytes(size?: number): string {
  if (size === undefined) return "";
  const units = ["B", "KB", "MB", "GB"];
  let value = size;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${value < 10 && unit > 0 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`;
}

/**
 * Resolve a qualified media reference to the public `/files` route, keeping the description suffix
 * and query; the message Channel is never used to guess ownership.
 */
export function fileHref(media: Pick<Media, "url">): string | undefined {
  const ref = parseFileReference(media.url ?? "");
  return ref ? `/files/${ref.path}` : undefined;
}

export { externalHref, externalNavigationHref };

/** mediaHref resolves a media URL: media:// maps to /files, public HTTP(S) is used directly. */
export function mediaHref(url?: string): string | undefined {
  if (!url) return undefined;
  return url.startsWith("media://") ? fileHref({ url }) : externalHref(url);
}

/** initials picks a short avatar label from a display name. */
export function initials(name?: string): string {
  let text = (name ?? "").trim();
  const tag = /^[【\[(（]([^】\])）]+)[】\])）]\s*/u.exec(text);
  if (tag) {
    const remainder = text.slice(tag[0].length).replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, "");
    if (/\p{Script=Han}/u.test(remainder)) text = remainder;
    else return [...tag[1].replace(/[^\p{L}\p{N}]/gu, "")].slice(0, 2).join("").toUpperCase() || "?";
  }
  text = text.replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, "");
  if (!text) return "?";
  const first = [...text][0];
  if (/\p{Script=Han}/u.test(first)) return first;
  const words = text.split(/\s+/).filter(Boolean);
  return (words.length > 1 ? words[0][0] + words[1][0] : text.slice(0, 2)).toUpperCase();
}

/** hueOf derives a stable avatar hue from an identifier. */
export function hueOf(id?: string): number {
  let h = 0;
  for (const ch of id ?? "") h = (h * 31 + ch.charCodeAt(0)) % 360;
  return h;
}

/** avatarPalette returns theme-aware background and foreground colors for initials avatars. */
export function avatarPalette(hue: number, isDark: boolean): { bg: string; fg: string } {
  if (isDark) {
    return {
      bg: `oklch(0.34 0.07 ${hue})`,
      fg: `oklch(0.88 0.05 ${hue})`,
    };
  }
  return {
    bg: `oklch(0.9 0.05 ${hue})`,
    fg: `oklch(0.38 0.08 ${hue})`,
  };
}

/** compactJSON pretty-prints unknown values for inspection panels. */
export function prettyJSON(value: unknown): string {
  if (value === undefined) return "";
  if (typeof value === "string") {
    try {
      return JSON.stringify(JSON.parse(value), null, 2);
    } catch {
      return value;
    }
  }
  return JSON.stringify(value, null, 2);
}
