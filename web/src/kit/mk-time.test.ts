// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "./index";
import { formatTime } from "./core/time";
import { getActiveTimeTickerCount, isSharedTimeTickerRunning } from "./elements/mk-time";

function shadowTime(el: MkTimeElement): HTMLTimeElement {
  const time = el.shadowRoot?.querySelector("time[part='time']");
  if (!(time instanceof HTMLTimeElement)) {
    throw new Error("missing shadow <time part='time'>");
  }
  return time;
}

describe("<mk-time> and formatTime", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(2026, 11, 6, 15, 30, 0));
  });

  afterEach(() => {
    document.body.replaceChildren();
    delete (window as { morning?: MorningViewBridge }).morning;
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("formats all 5 modes in English and Simplified Chinese", () => {
    const today = new Date(2026, 11, 6, 9, 5, 7).getTime();
    const yesterday = new Date(2026, 11, 5, 18, 45, 0).getTime();
    const earlierYear = new Date(2026, 4, 3, 12, 0, 0).getTime();
    const prevYear = new Date(2025, 0, 15, 8, 0, 0).getTime();

    expect(formatTime(today, { mode: "relative", locale: "en" })).toBe("Today 09:05");
    expect(formatTime(today, { mode: "relative", locale: "zh-Hans", seconds: true })).toBe("今天 09:05:07");
    expect(formatTime(yesterday, { mode: "relative", locale: "en" })).toBe("Yesterday 18:45");
    expect(formatTime(yesterday, { mode: "relative", locale: "zh-CN" })).toBe("昨天 18:45");
    expect(formatTime(earlierYear, { mode: "relative", locale: "en" })).toBe("3 May");
    expect(formatTime(earlierYear, { mode: "relative", locale: "zh-Hans" })).toBe("5月3日");
    expect(formatTime(prevYear, { mode: "relative", locale: "en" })).toBe("15 Jan 2025");
    expect(formatTime(prevYear, { mode: "relative", locale: "zh-Hans" })).toBe("2025年1月15日");

    expect(formatTime(today, { mode: "day", locale: "en" })).toBe("Today");
    expect(formatTime(today, { mode: "day", locale: "zh-Hans" })).toBe("今天");
    expect(formatTime(yesterday, { mode: "day", locale: "en" })).toBe("Yesterday");
    expect(formatTime(yesterday, { mode: "day", locale: "zh-Hans" })).toBe("昨天");

    expect(formatTime(today, { mode: "datetime" })).toBe("2026-12-06 09:05");
    expect(formatTime(today, { mode: "datetime", seconds: true })).toBe("2026-12-06 09:05:07");
    expect(formatTime(today, { mode: "date" })).toBe("2026-12-06");
    expect(formatTime(today, { mode: "time" })).toBe("09:05");
    expect(formatTime(today, { mode: "time", seconds: true })).toBe("09:05:07");
    expect(formatTime("0001-01-01T00:00:00Z")).toBe("");
    expect(formatTime("invalid-date")).toBe("");
    expect(formatTime(undefined)).toBe("");
  });

  it("updates live on window.morning.onContext locale changes without remounting", () => {
    let contextListener: ((ctx: MorningViewContext) => void) | undefined;
    let currentLocale = "en";
    const mockBridge = {
      get context(): MorningViewContext {
        return { slot: "page", locale: currentLocale };
      },
      onContext(fn: (ctx: MorningViewContext) => void) {
        contextListener = fn;
        fn({ slot: "page", locale: currentLocale });
        return () => {
          contextListener = undefined;
        };
      },
      get visibility(): MorningViewVisibility {
        return "visible";
      },
      onVisibility(fn: (v: MorningViewVisibility) => void) {
        fn("visible");
        return () => {};
      },
    } as unknown as MorningViewBridge;
    (window as { morning?: MorningViewBridge }).morning = mockBridge;

    const el = document.createElement("mk-time");
    el.value = new Date(2026, 11, 6, 10, 20, 30).toISOString();
    document.body.append(el);

    const time = shadowTime(el);
    expect(time.textContent).toBe("Today 10:20");
    expect(time.getAttribute("title")).toBe("2026-12-06 10:20:30");
    expect(time.getAttribute("datetime")).toBe(new Date(2026, 11, 6, 10, 20, 30).toISOString());

    currentLocale = "zh-Hans";
    contextListener?.({ slot: "page", locale: "zh-Hans" });
    expect(time.textContent).toBe("今天 10:20");

    el.mode = "day";
    expect(time.textContent).toBe("今天");

    el.locale = "en";
    expect(time.textContent).toBe("Today");
  });

  it("shares one 60s interval, pauses when hidden, and cleans up when disconnected", () => {
    let visListener: ((v: MorningViewVisibility) => void) | undefined;
    let currentVis: MorningViewVisibility = "visible";
    (window as { morning?: MorningViewBridge }).morning = {
      context: { slot: "page", locale: "en" },
      onContext: () => () => {},
      get visibility() {
        return currentVis;
      },
      onVisibility(fn: (v: MorningViewVisibility) => void) {
        visListener = fn;
        fn(currentVis);
        return () => {
          visListener = undefined;
        };
      },
    } as unknown as MorningViewBridge;

    const setIntervalSpy = vi.spyOn(globalThis, "setInterval");
    const clearIntervalSpy = vi.spyOn(globalThis, "clearInterval");

    const ts = new Date(2026, 11, 6, 23, 59, 0).toISOString();
    vi.setSystemTime(new Date(2026, 11, 6, 23, 59, 30));

    const first = document.createElement("mk-time");
    first.value = ts;
    const second = document.createElement("mk-time");
    second.value = ts;
    second.mode = "day";
    document.body.append(first, second);

    expect(getActiveTimeTickerCount()).toBe(2);
    expect(isSharedTimeTickerRunning()).toBe(true);
    expect(setIntervalSpy).toHaveBeenCalledTimes(1);
    expect(shadowTime(first).textContent).toBe("Today 23:59");
    expect(shadowTime(second).textContent).toBe("Today");

    vi.advanceTimersByTime(60_000);
    expect(shadowTime(first).textContent).toBe("Yesterday 23:59");
    expect(shadowTime(second).textContent).toBe("Yesterday");

    currentVis = "hidden";
    visListener?.("hidden");
    expect(isSharedTimeTickerRunning()).toBe(false);
    expect(clearIntervalSpy).toHaveBeenCalled();

    currentVis = "visible";
    visListener?.("visible");
    expect(isSharedTimeTickerRunning()).toBe(true);

    first.mode = "datetime";
    expect(getActiveTimeTickerCount()).toBe(1);
    second.remove();
    expect(getActiveTimeTickerCount()).toBe(0);
    expect(isSharedTimeTickerRunning()).toBe(false);
  });

  it("pauses when browser tab hides even while bridge stays visible, and refreshes immediately on return", () => {
    let visListener: ((v: MorningViewVisibility) => void) | undefined;
    let bridgeVis: MorningViewVisibility = "visible";
    (window as { morning?: MorningViewBridge }).morning = {
      context: { slot: "page", locale: "en" },
      onContext: () => () => {},
      get visibility() {
        return bridgeVis;
      },
      onVisibility(fn: (v: MorningViewVisibility) => void) {
        visListener = fn;
        fn(bridgeVis);
        return () => {
          visListener = undefined;
        };
      },
    } as unknown as MorningViewBridge;

    const setIntervalSpy = vi.spyOn(globalThis, "setInterval");
    const clearIntervalSpy = vi.spyOn(globalThis, "clearInterval");

    const ts = new Date(2026, 11, 6, 23, 59, 0).toISOString();
    vi.setSystemTime(new Date(2026, 11, 6, 23, 59, 30));

    const el = document.createElement("mk-time");
    el.value = ts;
    document.body.append(el);
    expect(isSharedTimeTickerRunning()).toBe(true);
    expect(setIntervalSpy).toHaveBeenCalledTimes(1);
    expect(shadowTime(el).textContent).toBe("Today 23:59");

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    document.dispatchEvent(new Event("visibilitychange"));
    expect(isSharedTimeTickerRunning()).toBe(false);
    expect(clearIntervalSpy).toHaveBeenCalledTimes(1);

    vi.setSystemTime(new Date(2026, 11, 7, 0, 1, 0));
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    document.dispatchEvent(new Event("visibilitychange"));
    expect(isSharedTimeTickerRunning()).toBe(true);
    expect(setIntervalSpy).toHaveBeenCalledTimes(2);
    expect(shadowTime(el).textContent).toBe("Yesterday 23:59");

    bridgeVis = "hidden";
    visListener?.("hidden");
    expect(isSharedTimeTickerRunning()).toBe(false);
    expect(clearIntervalSpy).toHaveBeenCalledTimes(2);

    vi.setSystemTime(new Date(2026, 11, 8, 0, 1, 0));
    bridgeVis = "visible";
    visListener?.("visible");
    expect(isSharedTimeTickerRunning()).toBe(true);
    expect(setIntervalSpy).toHaveBeenCalledTimes(3);
    expect(shadowTime(el).textContent).toBe("6 Dec");

    el.remove();
    expect(getActiveTimeTickerCount()).toBe(0);
    expect(isSharedTimeTickerRunning()).toBe(false);
  });

  it("preserves numeric value type on getter while reflecting value attribute", () => {
    const epoch = new Date(2026, 11, 6, 9, 5, 0).getTime();
    const el = document.createElement("mk-time");
    el.mode = "datetime";
    document.body.append(el);

    el.value = epoch;
    expect(el.value).toBe(epoch);
    expect(typeof el.value).toBe("number");
    expect(el.getAttribute("value")).toBe(String(epoch));
    expect(shadowTime(el).textContent).toBe("2026-12-06 09:05");

    el.setAttribute("value", "2026-12-06T10:15:00+08:00");
    expect(el.value).toBe("2026-12-06T10:15:00+08:00");
  });
});
