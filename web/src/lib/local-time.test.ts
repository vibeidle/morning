import { afterEach, expect, it, vi } from "vitest";
import { formatDateTime, fromLocalInput, toLocalInput } from "./utils";

afterEach(() => vi.unstubAllEnvs());

it("pins the default test timezone for literal UI expectations", () => {
  expect(formatDateTime("2026-01-01T00:15:30Z", true)).toBe("2026-01-01 08:15:30");
  expect(formatDateTime("2026-01-01T00:15:30Z")).toBe("2026-01-01 08:15");
  expect(formatDateTime("2026-01-01T00:15:30Z", false)).toBe("2026-01-01 08:15");
});

// Explicit winter/summer samples also catch a fixed offset in a DST-observing zone.
it.each([
  ["UTC", "2026-01-01T00:15:30Z", "2026-01-01 00:15:30", "2026-01-01 00:15", "2026-01-01T00:15", "2026-01-01T00:15:00.000Z"],
  ["Asia/Shanghai", "2026-01-01T00:15:30Z", "2026-01-01 08:15:30", "2026-01-01 08:15", "2026-01-01T08:15", "2025-12-31T16:15:00.000Z"],
  ["America/Los_Angeles", "2026-01-01T00:15:30Z", "2025-12-31 16:15:30", "2025-12-31 16:15", "2025-12-31T16:15", "2026-01-01T08:15:00.000Z"],
  ["UTC", "2026-07-01T00:15:30Z", "2026-07-01 00:15:30", "2026-07-01 00:15", "2026-07-01T00:15", "2026-07-01T00:15:00.000Z"],
  ["Asia/Shanghai", "2026-07-01T00:15:30Z", "2026-07-01 08:15:30", "2026-07-01 08:15", "2026-07-01T08:15", "2026-06-30T16:15:00.000Z"],
  ["America/Los_Angeles", "2026-07-01T00:15:30Z", "2026-06-30 17:15:30", "2026-06-30 17:15", "2026-06-30T17:15", "2026-07-01T07:15:00.000Z"],
])("uses local time in %s for %s", (zone, instant, display, minutes, input, submitted) => {
  vi.stubEnv("TZ", zone);
  expect(formatDateTime(instant, true)).toBe(display);
  expect(formatDateTime(instant)).toBe(minutes);
  expect(formatDateTime(instant, false)).toBe(minutes);
  expect(toLocalInput(instant)).toBe(input);
  const local = instant.startsWith("2026-01") ? "2026-01-01T00:15" : "2026-07-01T00:15";
  expect(fromLocalInput(local)).toBe(submitted);
});
