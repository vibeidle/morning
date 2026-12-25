import { useRef, useState, type KeyboardEvent, type Ref } from "react";
import { ChevronLeft, ChevronRight } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/form";
import { parseInput, type FieldInfo } from "@/lib/workspace-rows";
import { tableText as wt, workspaceLocale } from "@/locales/workspace";

const utc = "UTC";
const dayMillis = 86_400_000;
const dateKey = (date: Date) => date.toISOString().split("T", 1)[0];
const dateFormat = { year: "numeric", month: "short", day: "numeric", timeZone: utc } as const;
const englishDate = new Intl.DateTimeFormat("en-US", dateFormat);
const chineseDate = new Intl.DateTimeFormat("zh-CN", dateFormat);

function localParts(date: Date, timeZone: string) {
  const parts = Object.fromEntries(new Intl.DateTimeFormat("en-US", {
    timeZone, year: "numeric", month: "2-digit", day: "2-digit", era: "short", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
  }).formatToParts(date).map(({ type, value }) => [type, value]));
  const year = parts.era === "BC" ? 1 - Number(parts.year) : Number(parts.year);
  return { day: `${String(year).padStart(4, "0")}-${parts.month}-${parts.day}`, time: `${parts.hour}:${parts.minute}:${parts.second}` };
}

export function dateDraft(field: FieldInfo, value: unknown) {
  if (typeof value !== "string" || !Number.isFinite(Date.parse(value))) return { day: "", time: "" };
  if (!field.config.withTime) return { day: value, time: "" };
  const parts = localParts(new Date(value), field.config.timezone || utc);
  return { day: parts.day, time: parts.time.slice(0, 5) };
}

function calendarDay(value: string, today: string) {
  const query = value.trim();
  if (["today", wt("Today")].includes(query.toLowerCase())) return today;
  const short = /^(\d{1,2})\/(\d{1,2})$/.exec(query);
  return short ? `${today.slice(0, 4)}-${short[1].padStart(2, "0")}-${short[2].padStart(2, "0")}` : query;
}

export function dateValue(field: FieldInfo, value: string, time: string, original: unknown, now = new Date()) {
  if (!value.trim() && !time) return undefined;
  const zone = field.config.timezone || utc;
  const day = calendarDay(value, localParts(now, zone).day);
  if (!field.config.withTime) return parseInput(field, day);
  const originalDraft = dateDraft(field, original);
  if (day === originalDraft.day && time === originalDraft.time && typeof original === "string") return original;
  const clock = `${time || "00:00"}:00`;
  parseInput({ ...field, config: { withTime: false } }, day);
  if (!/^(?:[01]\d|2[0-3]):[0-5]\d:00$/.test(clock)) throw new Error(wt("InvalidDateTime"));
  const target = Date.parse(`${day}T${clock}Z`);
  const candidates = [-dayMillis, dayMillis].map(delta => {
    const sample = target + delta;
    const parts = localParts(new Date(sample), zone);
    return new Date(target + sample - Date.parse(`${parts.day}T${parts.time}Z`));
  }).filter(candidate => {
    if (!Number.isFinite(candidate.getTime())) return false;
    const parts = localParts(candidate, zone);
    return parts.day === day && parts.time === clock;
  }).sort((left, right) => left.getTime() - right.getTime());
  if (!candidates[0]) throw new Error(wt("InvalidDateTime"));
  return parseInput(field, candidates[0].toISOString());
}

export function dateLabel(day: string, locale = workspaceLocale()) {
  const date = new Date(`${day}T00:00:00Z`);
  if (!Number.isFinite(date.getTime())) return "";
  if (locale === "zh-CN") return chineseDate.format(date);
  const parts = Object.fromEntries(englishDate.formatToParts(date).map(({ type, value }) => [type, value]));
  return `${parts.day} ${parts.month} ${date.getUTCFullYear()}`;
}

export function DateEditor({ field, day, time, invalid, inputRef, changeDay, changeTime, choose, clear, keys }: {
  field: FieldInfo; day: string; time: string; invalid: string; inputRef: Ref<HTMLInputElement>;
  changeDay: (value: string) => void; changeTime: (value: string) => void;
  choose: (day: string) => void; clear: () => void; keys: (event: KeyboardEvent<HTMLElement>) => void;
}) {
  const today = localParts(new Date(), field.config.timezone || utc).day;
  const selected = calendarDay(day, today);
  const calendar = useRef<HTMLDivElement>(null);
  const [month, setMonth] = useState<string>();
  const first = new Date(`${month ?? (/^\d{4}-(0[1-9]|1[0-2])-\d{2}$/.test(selected) ? selected : today).slice(0, 7)}-01T00:00:00Z`);
  const monthName = new Intl.DateTimeFormat(workspaceLocale(), { year: "numeric", month: "long", timeZone: utc }).format(first);
  const weekday = new Intl.DateTimeFormat(workspaceLocale(), { weekday: "short", timeZone: utc });
  const last = new Date(first);
  last.setUTCMonth(last.getUTCMonth() + 1, 0);
  const weeks = Math.ceil((last.getUTCDate() + first.getUTCDay()) / 7);
  const days = Array.from({ length: weeks * 7 }, (_, index) => new Date(first.getTime() + (index - first.getUTCDay()) * dayMillis));
  const shiftMonth = (delta: number) => {
    const shifted = new Date(first);
    shifted.setUTCMonth(shifted.getUTCMonth() + delta);
    if (shifted.getUTCFullYear() >= 0 && shifted.getUTCFullYear() <= 9999) setMonth(dateKey(shifted).slice(0, 7));
  };
  const inputKeys = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.key === "ArrowDown" && !event.nativeEvent.isComposing) {
      event.preventDefault();
      const dayButton = calendar.current?.querySelector<HTMLButtonElement>('button[aria-pressed="true"]')
        ?? calendar.current?.querySelector<HTMLButtonElement>('button[aria-current="date"]')
        ?? calendar.current?.querySelector<HTMLButtonElement>("button:not(:disabled)");
      dayButton?.focus();
      return;
    }
    keys(event);
  };
  return <div className="space-y-2">
    <div className="flex gap-2">
      <Input ref={inputRef} aria-label={field.name} placeholder={wt("DateInputHint")} aria-invalid={!!invalid} value={day} onChange={event => { setMonth(undefined); changeDay(event.target.value); }} onKeyDown={inputKeys} />
      {field.config.withTime && <Input aria-label={wt("CellTime")} placeholder={wt("TimeInputHint")} aria-invalid={!!invalid} value={time} onChange={event => changeTime(event.target.value)} onKeyDown={inputKeys} className="w-20 shrink-0 tabular-nums" />}
    </div>
    {invalid && <p role="alert" className="text-xs text-destructive">{invalid}</p>}
    <div className="flex items-center justify-between">
      <Button type="button" size="icon" variant="ghost" aria-label={wt("PreviousMonth")} onClick={() => shiftMonth(-1)}><ChevronLeft /></Button>
      <span className="text-sm font-medium" aria-live="polite">{monthName}</span>
      <Button type="button" size="icon" variant="ghost" aria-label={wt("NextMonth")} onClick={() => shiftMonth(1)}><ChevronRight /></Button>
    </div>
    <div ref={calendar} className="grid grid-cols-7 text-center text-xs" onKeyDown={event => {
      const offsets: Record<string, number> = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7 };
      const offset = offsets[event.key];
      if (!offset) return;
      event.preventDefault();
      const buttons = Array.from(event.currentTarget.querySelectorAll("button"));
      const index = buttons.indexOf(event.target as HTMLButtonElement);
      buttons[index + offset]?.focus();
    }}>
      {days.slice(0, 7).map(date => <span key={dateKey(date)} className="pb-1 text-muted-foreground">{weekday.format(date)}</span>)}
      {days.map(date => {
        const key = dateKey(date);
        return <button key={key} type="button" aria-label={dateLabel(key)} aria-pressed={key === selected} aria-current={key === today ? "date" : undefined}
          onClick={() => choose(key)} disabled={date.getUTCFullYear() < 0 || date.getUTCFullYear() > 9999} className={`h-7 rounded-control tabular-nums ${key === selected ? "bg-primary text-primary-foreground" : `hover:bg-hover ${date.getUTCMonth() !== first.getUTCMonth() ? "text-muted-foreground" : ""}`}`}>
          {date.getUTCDate()}
        </button>;
      })}
    </div>
    <div className="flex justify-between border-t pt-1">
      <Button type="button" variant="ghost" size="sm" onClick={() => choose(today)}>{wt("TodayButton")}</Button>
      <Button type="button" variant="ghost" size="sm" onClick={clear}>{wt("Clear")}</Button>
    </div>
  </div>;
}
