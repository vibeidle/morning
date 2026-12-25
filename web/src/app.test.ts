import { readFileSync } from "node:fs";
import { expect, it } from "vitest";

const css = readFileSync("src/app.css", "utf8");

function value(selector: string, name: string) {
  const block = css.match(new RegExp(`${selector.replace(".", "\\.")}\\s*\\{([^}]+)\\}`))?.[1];
  const color = block?.match(new RegExp(`(?:^|;)\\s*${name}:\\s*(#[0-9a-f]{6})`, "i"))?.[1];
  if (!color) throw new Error(`Missing ${name} in ${selector}`);
  return color.slice(1).match(/../g)!.map((channel) => parseInt(channel, 16) / 255).map((channel) =>
    channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4,
  );
}

function contrast(left: number[], right: number[]) {
  const luminance = (color: number[]) => color[0] * 0.2126 + color[1] * 0.7152 + color[2] * 0.0722;
  const values = [luminance(left), luminance(right)].sort((a, b) => b - a);
  return (values[0] + 0.05) / (values[1] + 0.05);
}

it.each([":root", ".dark"])("keeps body text at AA contrast in %s", (selector) => {
  const background = value(selector, "--background");
  for (const token of ["--foreground", "--muted-foreground"]) {
    expect(contrast(value(selector, token), background), `${selector} ${token}`).toBeGreaterThanOrEqual(4.5);
  }
});

it("sets the shell metrics and removes the old secondary-pane token", () => {
  expect(css).toContain("--sidebar-width: 200px");
  expect(css).toContain("--topbar-height: 44px");
  expect(css).toContain("--spacing-sidebar: var(--sidebar-width)");
  expect(css).not.toMatch(/--pane\s*:/);
});
