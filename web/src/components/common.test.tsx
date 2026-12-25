// @vitest-environment jsdom
import { afterEach, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { statusLabel, StatusBadge } from "@/components/common";
import { chooseLocale } from "@/locales/locale-state";

afterEach(() => { cleanup(); chooseLocale(""); });

it("resolves status labels in the active locale", () => {
  chooseLocale("en");
  const { rerender } = render(<StatusBadge status="running" />);
  expect(screen.getByText("Running")).toBeTruthy();
  chooseLocale("zh-Hans");
  rerender(<StatusBadge status="running" />);
  expect(screen.getByText("进行中")).toBeTruthy();
  expect(statusLabel("running")).toBe("进行中");
  chooseLocale("en");
  rerender(<StatusBadge status="running" />);
  expect(screen.getByText("Running")).toBeTruthy();
  expect(statusLabel("running")).toBe("Running");
});
