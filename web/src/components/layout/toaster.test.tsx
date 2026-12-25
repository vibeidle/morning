import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import { LocaleProvider } from "@/locales/runtime";

vi.hoisted(() => {
  Object.defineProperty(window, "matchMedia", {
    writable: true,
    value: () => ({ matches: false, media: "", addEventListener: () => {}, removeEventListener: () => {} }),
  });
});

import { ThemedToaster } from "./toaster";

afterEach(() => {
  cleanup();
  chooseLocale("");
});

it("localizes the toast region accessible name and follows live language switches", () => {
  chooseLocale("zh-Hans");
  render(<LocaleProvider><ThemedToaster /></LocaleProvider>);
  const region = screen.getByRole("region");
  expect(region.getAttribute("aria-label")).toMatch(/^通知\s/);
  expect(region.getAttribute("aria-label")).not.toContain("Notifications");

  act(() => chooseLocale("en"));
  expect(region.getAttribute("aria-label")).toMatch(/^Notifications\s/);
  expect(region.getAttribute("aria-label")).not.toContain("通知");

  act(() => chooseLocale("zh-Hans"));
  expect(region.getAttribute("aria-label")).toMatch(/^通知\s/);
  expect(region.getAttribute("aria-label")).not.toContain("Notifications");
});
