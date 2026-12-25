import { afterEach, expect, it, vi } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import { rowField } from "@/test/row-fixtures";
import { dateDraft, dateLabel, dateValue } from "./date";

const due = rowField("due", "Due", "date");
const meeting = { ...due, config: { withTime: true, timezone: "America/New_York" } };

afterEach(() => vi.restoreAllMocks());

it("writes real calendar days, using the field zone for today and month/day shorthand", () => {
  const newYearUTC = new Date("2027-01-01T00:30:00Z");
  const newYorkDue = { ...due, config: { timezone: "America/New_York" } };
  expect(dateValue(newYorkDue, "today", "", undefined, newYearUTC)).toBe("2026-12-31");
  expect(dateValue(newYorkDue, "9/9", "", undefined, newYearUTC)).toBe("2026-09-09");
  expect(() => dateValue(due, "2026-02-29", "", undefined)).toThrow();
  expect(dateValue(due, "", "", null)).toBeUndefined();
});

it("converts a field-local clock to a real instant without silently moving a DST gap", () => {
  expect(dateValue(meeting, "2026-11-26", "14:30", undefined)).toBe("2026-11-26T19:30:00.000Z");
  expect(dateDraft(meeting, "2026-11-27T03:30:00+08:00")).toEqual({ day: "2026-11-26", time: "14:30" });
  expect(() => dateValue(meeting, "2026-03-08", "02:30", undefined)).toThrow();
  expect(dateValue(meeting, "2026-11-01", "01:30", undefined)).toBe("2026-11-01T05:30:00.000Z");
  const original = "2026-11-01T06:30:51.123456789Z";
  expect(dateValue(meeting, "2026-11-01", "01:30", original)).toBe(original);
});

it("uses the first supported language for date formatting and input", () => {
  const languages = vi.spyOn(navigator, "languages", "get");
  languages.mockReturnValue(["fr-FR", "en-US"]);
  chooseLocale("");
  expect(dateLabel("2026-09-09")).toBe("9 Sep 2026");
  languages.mockReturnValue(["en-US", "zh-TW"]);
  chooseLocale("");
  expect(dateLabel("2026-09-09")).toBe("9 Sep 2026");
  languages.mockReturnValue(["zh-TW", "en-US"]);
  chooseLocale("");
  expect(dateLabel("2026-09-09")).toBe("2026年9月9日");
  expect(dateValue(due, "今天", "", undefined, new Date("2026-09-09T03:00:00Z"))).toBe("2026-09-09");
});
