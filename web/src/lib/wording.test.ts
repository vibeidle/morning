import { expect, it } from "vitest";
import { shared, sharedEnglish } from "@/locales/shared";
import { formatCalendarDay, formatDuration, formatRelative, formatSpan } from "./utils";
import { formatSchedule } from "./schedule";

it("names detail facts in each interface language without translating a source identity", () => {
  expect(sharedEnglish.recordAt("Today 16:29")).toBe("Agent record · today 16:29");
  expect(sharedEnglish.recordAt("2 Mar 2025")).toBe("Agent record · 2 Mar 2025");
  expect(shared.recordAt("今天 16:29")).toBe("过程记录 · 今天 16:29");
  expect([sharedEnglish.entries, sharedEnglish.statusOffline, sharedEnglish.unavailableChannel, sharedEnglish.unavailableSession, sharedEnglish.sessionsCount(2)])
    .toEqual(["Entries", "Offline", "Unavailable Channel", "Unavailable session", "2 sessions"]);
});

it.each([
  ["0 9 * * 1", "每周一 09:00", "Every Monday at 09:00"],
  ["5 8 * * FRI", "每周五 08:05", "Every Friday at 08:05"],
  ["5 8 * * *", "每天 08:05", "Every day at 08:05"],
  ["0 18 25 * *", "每月25日 18:00", "On day 25 of every month at 18:00"],
  ["*/15 * * * *", "每 15 分钟", "Every 15 minutes"],
  ["*/7 * * * *", "*/7 * * * *（自定义）", "*/7 * * * * (Custom)"],
  ["0 9 * * 1-5", "0 9 * * 1-5（自定义）", "0 9 * * 1-5 (Custom)"],
  ["0 9 7 3 1", "0 9 7 3 1（自定义）", "0 9 7 3 1 (Custom)"],
])("describes only the days and intervals denoted by %s", (cron, chinese, english) => {
  const task = { trigger: "cron" as const, cron, messageFilters: [] };
  expect(formatSchedule(task)).toBe(chinese);
  expect(formatSchedule(task, sharedEnglish)).toBe(english);
});

it("expresses interval settings without rounding or losing manual triggers", () => {
  const interval = { trigger: "interval" as const, messageFilters: [] };
  expect(formatSchedule({ ...interval, everySeconds: 3600 }, sharedEnglish)).toBe("Every hour");
  expect(formatSchedule({ ...interval, everySeconds: 7200 })).toBe("每 2 小时");
  expect(formatSchedule({ ...interval, everySeconds: 900 })).toBe("每 15 分钟");
  expect(formatSchedule({ ...interval, everySeconds: 61 })).toBe("每 61 秒");
  expect(formatSchedule({ trigger: "manual", messageFilters: [] }, sharedEnglish)).toBe("Manual");
});

it("describes times by local calendar day, including across New Year", () => {
  const now = new Date(2026, 0, 1, 18);
  const today = new Date(2026, 0, 1, 16, 29).toISOString();
  const yesterday = new Date(2025, 11, 31, 9, 10).toISOString();
  expect(formatRelative(today, now)).toBe("今天 16:29");
  expect(formatRelative(yesterday, now, sharedEnglish)).toBe("Yesterday 09:10");
  expect(formatRelative(yesterday, now)).toBe("昨天 09:10");
  expect(formatRelative("2026-11-20T12:30:00+08:00", now)).toBe("11月20日");
  expect(formatRelative("2025-03-02T12:30:00+08:00", now, sharedEnglish)).toBe("2 Mar 2025");
  expect(formatRelative("0001-01-01T00:00:00Z", now)).toBe("");
  expect(formatCalendarDay(today, now)).toBe("今天");
  expect(formatCalendarDay(today, now, sharedEnglish)).toBe("Today");
  expect(formatCalendarDay(yesterday, now)).toBe("昨天");
  expect(formatCalendarDay(yesterday, now, sharedEnglish)).toBe("Yesterday");
  expect(formatCalendarDay("2026-11-20T12:30:00+08:00", now)).toBe("11月20日");
  expect(formatCalendarDay("2025-03-02T12:30:00+08:00", now, sharedEnglish)).toBe("2 Mar 2025");
});

it("distinguishes an absent duration from a measured zero and subsecond run", () => {
  expect(formatDuration(undefined, "2026-11-23T16:29:00Z")).toBe("");
  expect(formatDuration("2026-11-23T16:29:00Z", undefined)).toBe("");
  expect(formatSpan(0, sharedEnglish)).toBe("Under 1 second");
  expect(formatSpan(999)).toBe("不到 1 秒");
  expect(formatSpan(192000, shared)).toBe("3 分 12 秒");
  expect(formatSpan(192000, sharedEnglish)).toBe("3 min 12 s");
});
