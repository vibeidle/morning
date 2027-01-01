// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, render, screen } from "@testing-library/react";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { compile } from "tailwindcss";
import ts from "typescript";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Th } from "@/components/common";
import { SettingsPageContent } from "@/components/settings/settings-page-layout";
import { Button, buttonVariants } from "@/components/ui/button";
import { Badge, badgeVariants, StatusDot } from "@/components/ui/display";
import { Checkbox, Field, FormAdvancedSection, FormRow, FormSection, Input, Switch } from "@/components/ui/form";
import { TooltipProvider } from "@/components/ui/menu";
import { readCanvasPalette } from "@/components/table/canvas/canvas-renderer";
import { sectionToneClass } from "@/components/table/record-page-designer";
import { TOKEN_FALLBACK_CSS } from "@/kit/core/tokens";
import { client } from "@/lib/api";
import { events } from "@/lib/events";
import { BOT_AVATAR_COLORS, BOT_AVATAR_MASCOTS } from "@/lib/bot-avatar";
import { BOT_AVATAR_SHAPES } from "@/lib/bot-avatar-shapes";
import { PLUGIN_THEME_TOKENS } from "@/lib/view-bridge/types";
import { chooseLocale } from "@/locales/locale-state";
import AssistantPage from "@/pages/assistant";
import ChatPage from "@/pages/chat";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

const webRoot = join(dirname(fileURLToPath(import.meta.url)), "../../..");
const srcRoot = join(webRoot, "src");
const cssPath = join(srcRoot, "app.css");
const cssSource = readFileSync(cssPath, "utf8");
const emojiPattern = /\p{Extended_Pictographic}/gu;
const allowedSymbols = new Set(["©", "®", "™"]);
const cssPackages: Record<string, string> = {
  tailwindcss: "tailwindcss/index.css",
  "tw-animate-css": "tw-animate-css/dist/tw-animate.css",
};

type CompiledRule = {
  selector: string;
  pseudo?: "focus" | "focus-visible";
  layer: number;
  order: number;
  declarations: [string, string][];
};

function collectSourceFiles(dir: string): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) {
      if (entry.name === "test") continue;
      out.push(...collectSourceFiles(full));
    } else if (/\.(ts|tsx)$/.test(entry.name) && !/\.(test|spec)\.(ts|tsx)$/.test(entry.name)) {
      out.push(full);
    }
  }
  return out;
}

function parseBlockTokens(css: string, selector: string): Map<string, string> {
  const pattern = new RegExp(`(?:^|\\n)\\s*${selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*\\{([\\s\\S]*?)\\n\\}`, "m");
  const match = pattern.exec(css);
  if (!match) throw new Error(`missing CSS block for ${selector}`);
  const tokens = new Map<string, string>();
  for (const decl of match[1].matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) {
    tokens.set(decl[1], decl[2].trim());
  }
  return tokens;
}

function hexToRgb(hex: string): [number, number, number] {
  const clean = hex.replace("#", "");
  if (clean.length !== 6) throw new Error(`expected 6-digit hex color, got ${hex}`);
  return [
    Number.parseInt(clean.slice(0, 2), 16),
    Number.parseInt(clean.slice(2, 4), 16),
    Number.parseInt(clean.slice(4, 6), 16),
  ];
}

function relativeLuminance([r, g, b]: [number, number, number]): number {
  const channel = (v: number) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(r) + 0.7152 * channel(g) + 0.0722 * channel(b);
}

function resolveCssToken(value: string, primaryMap: Map<string, string>, fallbackMap?: Map<string, string>): string {
  let resolved = value.trim();
  for (let i = 0; i < 6 && resolved.includes("var("); i++) {
    resolved = resolved.replace(/var\((--[\w-]+)\)/g, (_, name: string) => {
      return primaryMap.get(name) ?? fallbackMap?.get(name) ?? `var(${name})`;
    });
  }
  return resolved;
}

function normalizeCssValue(value: string): string {
  return value
    .trim()
    .toLowerCase()
    .replace(/#([0-9a-f])([0-9a-f])([0-9a-f])\b/g, "#$1$1$2$2$3$3")
    .replace(/\s*\/\s*/g, "/")
    .replace(/\s*,\s*/g, ",")
    .replace(/\s+/g, " ")
    .replace(/(?<![\d.])0+(\.\d+)/g, "$1")
    .replace(/(\.\d*?[1-9])0+(?![\d])/g, "$1")
    .replace(/\.0+(?![\d])/g, "");
}

function parseKitFallbackValues(css: string): { light: Map<string, string>; dark: Map<string, string> } {
  const supportsIdx = css.indexOf("@supports");
  const lightSection = supportsIdx >= 0 ? css.slice(0, supportsIdx) : css;
  const darkSection = supportsIdx >= 0 ? css.slice(supportsIdx) : "";
  const light = new Map<string, string>();
  const dark = new Map<string, string>();

  const extractArgs = (section: string, start: number): string => {
    let depth = 0;
    for (let i = start; i < section.length; i++) {
      if (section[i] === "(") depth++;
      else if (section[i] === ")") {
        if (depth === 0) return section.slice(start, i).trim();
        depth--;
      }
    }
    return section.slice(start).trim();
  };

  for (const match of lightSection.matchAll(/var\(--morning-([\w-]+),/g)) {
    const name = match[1];
    const start = match.index + match[0].length;
    light.set(name, extractArgs(lightSection, start));
  }

  for (const match of darkSection.matchAll(/var\(--morning-([\w-]+),light-dark\(/g)) {
    const name = match[1];
    const start = match.index + match[0].length;
    const args = extractArgs(darkSection, start);
    let depth = 0;
    let splitAt = -1;
    for (let i = 0; i < args.length; i++) {
      if (args[i] === "(") depth++;
      else if (args[i] === ")") depth--;
      else if (args[i] === "," && depth === 0) {
        splitAt = i;
        break;
      }
    }
    if (splitAt > 0) {
      dark.set(name, args.slice(splitAt + 1).trim());
    }
  }

  return { light, dark };
}

function contrastRatio(fgHex: string, bgHex: string): number {
  const l1 = relativeLuminance(hexToRgb(fgHex));
  const l2 = relativeLuminance(hexToRgb(bgHex));
  const lighter = Math.max(l1, l2);
  const darker = Math.min(l1, l2);
  return (lighter + 0.05) / (darker + 0.05);
}

async function compileUtilities(classes: string[]): Promise<CompiledRule[]> {
  const compiler = await compile(cssSource, {
    base: srcRoot,
    loadStylesheet: async (id: string) => {
      const path = join(webRoot, "node_modules", cssPackages[id] ?? id);
      return { path, base: dirname(path), content: readFileSync(path, "utf8") };
    },
  });
  const text = compiler.build(classes).replace(/\/\*[\s\S]*?\*\//g, "");
  const layers: string[] = [];
  const rules: CompiledRule[] = [];
  let order = 0;

  function parseRule(selector: string, from: number, layer: number, applies: boolean, pseudo?: "focus" | "focus-visible"): number {
    let i = from;
    let start = from;
    const declarations: [string, string][] = [];
    while (i < text.length) {
      const ch = text[i];
      if (ch === "}") {
        const tail = text.slice(start, i).trim();
        if (tail) addDecl(declarations, tail);
        if (applies && declarations.length) rules.push({ selector, pseudo, layer, order: order++, declarations });
        return i + 1;
      }
      if (ch === ";") {
        addDecl(declarations, text.slice(start, i).trim());
        start = ++i;
        continue;
      }
      if (ch === "{") {
        const nested = text.slice(start, i).trim();
        if (nested === "&:focus" || nested === "&:focus-visible") {
          i = parseRule(selector, i + 1, layer, applies, nested === "&:focus" ? "focus" : "focus-visible");
        } else {
          i = parseBlock(i + 1, layer, false);
        }
        start = i;
        continue;
      }
      i++;
    }
    return i;
  }

  function parseBlock(from: number, layer: number, applies: boolean): number {
    let i = from;
    let start = from;
    while (i < text.length) {
      const ch = text[i];
      if (ch === "}") return i + 1;
      if (ch === ";") {
        const statement = text.slice(start, i).trim();
        const names = /^@layer\s+([^{]+)$/.exec(statement);
        if (names) {
          for (const name of names[1].split(",").map((n) => n.trim())) {
            if (!layers.includes(name)) layers.push(name);
          }
        }
        start = ++i;
        continue;
      }
      if (ch !== "{") {
        i++;
        continue;
      }
      const prelude = text.slice(start, i).trim();
      const layerMatch = /^@layer\s+([\w-]+)$/.exec(prelude);
      if (layerMatch) {
        if (!layers.includes(layerMatch[1])) layers.push(layerMatch[1]);
        i = parseBlock(i + 1, layers.indexOf(layerMatch[1]), applies);
      } else if (prelude.startsWith("@")) {
        i = parseBlock(i + 1, layer, false);
      } else {
        const focusPseudo = prelude.endsWith(":focus-visible") ? "focus-visible" : prelude.endsWith(":focus") ? "focus" : undefined;
        const cleanSelector = focusPseudo ? prelude.slice(0, -focusPseudo.length - 1) : prelude;
        i = parseRule(cleanSelector, i + 1, layer, applies, focusPseudo);
      }
      start = i;
    }
    return i;
  }

  parseBlock(0, Number.POSITIVE_INFINITY, true);
  return rules;
}

function addDecl(declarations: [string, string][], raw: string) {
  const colon = raw.indexOf(":");
  if (colon <= 0) return;
  const name = raw.slice(0, colon).trim();
  const value = raw.slice(colon + 1).trim();
  if (name && value) declarations.push([name, value]);
}

function selectorMatches(element: Element, selector: string): boolean {
  for (const part of selector.split(/(?<!\\),/).map((s) => s.trim())) {
    if (!part) continue;
    try {
      if (element.matches(part)) return true;
    } catch {
      continue;
    }
  }
  return false;
}

function cascadedValue(rules: CompiledRule[], element: Element, property: string, state?: "focus" | "focus-visible"): string | undefined {
  const matched = rules
    .filter((rule) => (!rule.pseudo || rule.pseudo === state) && selectorMatches(element, rule.selector))
    .sort((a, b) => a.layer - b.layer || (a.pseudo ? 1 : 0) - (b.pseudo ? 1 : 0) || a.order - b.order);
  let value: string | undefined;
  for (const rule of matched) {
    for (const [name, propValue] of rule.declarations) {
      if (name === property) value = propValue;
    }
  }
  return value;
}

function numericPx(value: string | undefined): number {
  if (!value) return 0;
  const match = /^([0-9.]+)(px)?$/.exec(value.trim());
  return match ? Number.parseFloat(match[1]) : Number.NaN;
}

function isZeroShadow(value: string | undefined): boolean {
  if (!value) return true;
  const trimmed = value.trim();
  if (trimmed === "none") return true;
  if (/^0(px)?\s+0(px)?\s+(#0000|rgb\(0\s+0\s+0\s*\/\s*0\))$/.test(trimmed)) return true;
  if (/^inset\s+0\s+0\s+0\s+0px\b/.test(trimmed)) return true;
  return /0\s+0\s+0\s+calc\(0px\s*\+\s*var\(--tw-ring-offset-width\)\)/.test(trimmed);
}

function assertSingleBorderComposer(rules: CompiledRule[], outer: HTMLElement, textarea: HTMLTextAreaElement, name: string) {
  const outerBorder = cascadedValue(rules, outer, "border-width");
  const outerBorderStyle = cascadedValue(rules, outer, "border-style");
  expect(numericPx(outerBorder), `${name} outer wrapper must own a positive border`).toBeGreaterThan(0);
  expect(outerBorderStyle, `${name} outer wrapper border-style`).not.toBe("none");

  expect(textarea.style.border, `${name} inner textarea inline border`).toBe("");
  expect(textarea.style.borderWidth, `${name} inner textarea inline borderWidth`).toBe("");
  expect(textarea.style.boxShadow, `${name} inner textarea inline boxShadow`).toBe("");

  for (const prop of ["border-width", "border-top-width", "border-right-width", "border-bottom-width", "border-left-width"]) {
    const val = cascadedValue(rules, textarea, prop);
    expect(numericPx(val), `${name} inner textarea ${prop} must be 0px`).toBe(0);
  }
  expect(cascadedValue(rules, textarea, "background-color"), `${name} inner textarea background`).toBe("transparent");
  expect(isZeroShadow(cascadedValue(rules, textarea, "--tw-inset-ring-shadow")), `${name} inner textarea resting inset-ring must be zero`).toBe(true);
  expect(isZeroShadow(cascadedValue(rules, textarea, "--tw-inset-ring-shadow", "focus")), `${name} inner textarea focus inset-ring must be zero`).toBe(true);
  expect(isZeroShadow(cascadedValue(rules, textarea, "--tw-ring-shadow", "focus")), `${name} inner textarea focus ring must be zero`).toBe(true);
  expect(isZeroShadow(cascadedValue(rules, textarea, "--tw-inset-ring-shadow", "focus-visible")), `${name} inner textarea focus-visible inset-ring must be zero`).toBe(true);
  expect(isZeroShadow(cascadedValue(rules, textarea, "--tw-ring-shadow", "focus-visible")), `${name} inner textarea focus-visible ring must be zero`).toBe(true);
}

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

describe("design anti-drift contracts", () => {
  beforeEach(() => chooseLocale("en"));
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("forbids emoji characters across web/src production sources", () => {
    const offenders: string[] = [];
    for (const file of collectSourceFiles(srcRoot)) {
      const content = readFileSync(file, "utf8");
      const matches = [...content.matchAll(emojiPattern)]
        .map((m) => m[0])
        .filter((ch) => !allowedSymbols.has(ch));
      if (matches.length > 0) {
        offenders.push(`${relative(webRoot, file)}: ${[...new Set(matches)].join(" ")}`);
      }
    }
    expect(offenders).toEqual([]);
  });

  it("enforces WCAG contrast ratios in both Light and Dark Graphite themes", () => {
    const light = parseBlockTokens(cssSource, ":root");
    const dark = parseBlockTokens(cssSource, ".dark");

    for (const [name, tokens] of [["light", light], ["dark", dark]] as const) {
      const bg = tokens.get("--background")!;
      const sidebar = tokens.get("--sidebar")!;
      const fg = tokens.get("--foreground")!;
      const muted = tokens.get("--muted-foreground")!;
      const faint = tokens.get("--faint")!;
      const primary = tokens.get("--primary")!;
      const primaryFg = tokens.get("--primary-foreground")!;
      const primarySoft = tokens.get("--primary-soft")!;
      const ring = tokens.get("--ring")!;
      const highlight = tokens.get("--highlight")!;
      const moneySoft = tokens.get("--money-soft")!;
      const moneyFg = tokens.get("--money-foreground")!;
      const mediaOverlay = tokens.get("--media-overlay")!;
      const mediaOverlayFg = tokens.get("--media-overlay-foreground")!;
      const overlayMatch = /^rgb\(\s*(\d+)\s+(\d+)\s+(\d+)\s*\/\s*([0-9.]+)\s*\)$/.exec(mediaOverlay);
      expect(overlayMatch, `${name} --media-overlay rgb format`).not.toBeNull();
      const [, rStr, gStr, bStr, aStr] = overlayMatch!;
      const alpha = Number(aStr);
      const compositeHex = (channel: number) =>
        Math.round(channel * alpha + 255 * (1 - alpha))
          .toString(16)
          .padStart(2, "0");
      const mediaOverlayComposite = `#${compositeHex(Number(rStr))}${compositeHex(Number(gStr))}${compositeHex(Number(bStr))}`;

      expect(contrastRatio(fg, bg), `${name} foreground/background`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(muted, bg), `${name} muted-foreground/background`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(muted, sidebar), `${name} muted-foreground/sidebar`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(faint, bg), `${name} faint/background`).toBeGreaterThanOrEqual(3.0);
      expect(contrastRatio(primaryFg, primary), `${name} primary-foreground/primary`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(primary, primarySoft), `${name} primary/primary-soft`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(ring, bg), `${name} ring/background`).toBeGreaterThanOrEqual(3.0);
      expect(contrastRatio(fg, highlight), `${name} foreground/highlight`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(muted, highlight), `${name} muted-foreground/highlight`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(moneyFg, moneySoft), `${name} money-foreground/money-soft`).toBeGreaterThanOrEqual(4.5);
      expect(contrastRatio(mediaOverlayFg, mediaOverlayComposite), `${name} media-overlay-foreground over white composite`).toBeGreaterThanOrEqual(4.5);
    }
  });

  it("uses Graphite monochrome primary tokens and forbids legacy cobalt blue primary values", () => {
    const light = parseBlockTokens(cssSource, ":root");
    const dark = parseBlockTokens(cssSource, ".dark");

    expect(light.get("--primary")).toBe("#1c1c21");
    expect(light.get("--primary-foreground")).toBe("#ffffff");
    expect(light.get("--primary-soft")).toBe("#ededf1");
    expect(light.get("--selected")).toBe("#ededf1");
    expect(light.get("--ring")).toBe("#707079");
    expect(light.get("--cell-selected")).toBe("rgb(28 28 33 / 0.06)");
    expect(light.get("--cell-range")).toBe("rgb(28 28 33 / 0.12)");

    expect(dark.get("--primary")).toBe("#ededf1");
    expect(dark.get("--primary-foreground")).toBe("#18181b");
    expect(dark.get("--primary-soft")).toBe("#2c2c32");
    expect(dark.get("--selected")).toBe("#2c2c32");
    expect(dark.get("--ring")).toBe("#a1a1aa");
    expect(dark.get("--cell-selected")).toBe("rgb(237 237 241 / 0.08)");
    expect(dark.get("--cell-range")).toBe("rgb(237 237 241 / 0.16)");

    expect(light.get("--primary")).not.toBe("#2f6bd6");
    expect(dark.get("--primary")).not.toBe("#6ea0f2");
  });

  it("keeps literal blue record-page tone and canvas fallback decoupled from legacy cobalt primary", () => {
    const blueSection = sectionToneClass("blue", false);
    expect(blueSection).toContain("option-6-bg");
    expect(blueSection).not.toContain("primary-soft");

    const lightPalette = readCanvasPalette(null);
    expect(lightPalette.primary).toBe("rgb(28 28 33)");
    expect(lightPalette.cellSelected).toBe("rgb(28 28 33 / 0.06)");
    expect(lightPalette.cellRange).toBe("rgb(28 28 33 / 0.12)");

    document.documentElement.classList.add("dark");
    try {
      const darkPalette = readCanvasPalette(null);
      expect(darkPalette.primary).toBe("rgb(237 237 241)");
      expect(darkPalette.primaryForeground).toBe("rgb(24 24 27)");
      expect(darkPalette.cellSelected).toBe("rgb(237 237 241 / 0.08)");
      expect(darkPalette.cellRange).toBe("rgb(237 237 241 / 0.16)");
    } finally {
      document.documentElement.classList.remove("dark");
    }
  });

  it("ensures Switch, Checkbox, and primary Badge use high-contrast Graphite classes across light and dark states", () => {
    const view = render(
      <div>
        <Switch aria-label="Toggle" />
        <Checkbox aria-label="Accept" />
        <Badge tone="primary">Graphite</Badge>
      </div>,
    );
    const sw = screen.getByRole("switch", { name: "Toggle" });
    const thumb = sw.querySelector("span")!;
    expect(sw.className).toContain("data-[state=checked]:bg-primary");
    expect(sw.className).toContain("focus-visible:ring-ring");
    expect(sw.className).not.toContain("ring-ring/50");
    expect(thumb.className).toContain("dark:data-[state=unchecked]:bg-foreground");
    expect(thumb.className).toContain("data-[state=checked]:bg-primary-foreground");

    const cb = screen.getByRole("checkbox", { name: "Accept" });
    expect(cb.className).toContain("data-[state=checked]:bg-primary");
    expect(cb.className).toContain("data-[state=checked]:text-primary-foreground");
    expect(cb.className).not.toContain("ring-ring/50");

    const badge = screen.getByText("Graphite");
    expect(badge.className).toContain("bg-primary-soft");
    expect(badge.className).toContain("text-primary");
    view.unmount();
  });

  it("sets v5 slim sidebar and unified 228px subnav width tokens", () => {
    const light = parseBlockTokens(cssSource, ":root");
    expect(light.get("--sidebar-width")).toBe("200px");
    expect(light.get("--subnav-width")).toBe("228px");
    expect(light.get("--subnav-width-wide")).toBe("228px");
    expect(light.get("--topbar-height")).toBe("44px");
  });

  it("locks --container-settings to 1200px and compiles max-w-(--container-settings)", async () => {
    const theme = parseBlockTokens(cssSource, "@theme");
    expect(theme.get("--container-settings")).toBe("1200px");
    const rules = await compileUtilities(["max-w-(--container-settings)"]);
    const el = document.createElement("div");
    el.className = "max-w-(--container-settings)";
    expect(cascadedValue(rules, el, "max-width")).toBe("var(--container-settings)");
  });

  it("uses Graphite active-selection tokens and zero-offset document first paragraph", () => {
    const light = parseBlockTokens(cssSource, ":root");
    const dark = parseBlockTokens(cssSource, ".dark");
    expect(light.get("--sidebar-active-bg")).toBeTruthy();
    expect(dark.get("--sidebar-active-bg")).toBeTruthy();
    expect(light.get("--mark")).toBeTruthy();
    expect(cssSource).not.toMatch(/\.document-editor\s+\.ProseMirror\s*>\s*p:first-child\s*\{\s*margin-inline:\s*2px/);
  });

  it("hides native WebKit search cancel buttons inside @layer base", () => {
    const baseMatch = /@layer\s+base\s*\{([\s\S]*?)\n\}/m.exec(cssSource);
    expect(baseMatch, "missing @layer base block").not.toBeNull();
    const baseCSS = baseMatch![1];
    expect(baseCSS).toContain('input[type="search"]::-webkit-search-cancel-button');
    expect(baseCSS).toMatch(/-webkit-appearance:\s*none;/);
    expect(baseCSS).toMatch(/appearance:\s*none;/);
  });

  it("maintains exact 33 --morning-* token parity across view-bridge types, kit tokens, and app.css", () => {
    const rootTokens = parseBlockTokens(cssSource, ":root");
    const darkTokens = parseBlockTokens(cssSource, ".dark");
    const rootNames = [...rootTokens.keys()].map((name) => name.slice(2)).sort();
    const bridgeMap = new Map(PLUGIN_THEME_TOKENS.map(([name, light, dark]) => [name, { light, dark }]));
    const bridgeNames = [...bridgeMap.keys()].sort();

    expect(bridgeNames).toEqual(rootNames);
    for (const [name, { light, dark }] of bridgeMap.entries()) {
      const cssLight = resolveCssToken(rootTokens.get(`--${name}`)!, rootTokens);
      expect(normalizeCssValue(light), `light value drift for --${name} in view-bridge/types.ts`).toBe(normalizeCssValue(cssLight));
      const rawDark = darkTokens.get(`--${name}`);
      if (rawDark !== undefined) {
        const cssDark = resolveCssToken(rawDark, darkTokens, rootTokens);
        expect(dark, `missing dark value for --${name} in view-bridge/types.ts`).toBeTruthy();
        expect(normalizeCssValue(dark!), `dark value drift for --${name} in view-bridge/types.ts`).toBe(normalizeCssValue(cssDark));
      }
    }

    const kitValues = parseKitFallbackValues(TOKEN_FALLBACK_CSS);
    const kitNames = [...new Set([...TOKEN_FALLBACK_CSS.matchAll(/var\(--morning-([\w-]+),/g)].map((m) => m[1]))];
    expect(kitNames).toHaveLength(33);
    for (const name of kitNames) {
      expect(bridgeMap.has(name), `missing --morning-${name} in view-bridge/types.ts`).toBe(true);
      expect(rootTokens.has(`--${name}`), `missing --${name} in app.css :root`).toBe(true);
      const cssLight = resolveCssToken(rootTokens.get(`--${name}`)!, rootTokens);
      expect(normalizeCssValue(kitValues.light.get(name)!), `light value drift for --morning-${name} in kit/core/tokens.ts`).toBe(normalizeCssValue(cssLight));
    }

    const darkKitNames = [...new Set([...TOKEN_FALLBACK_CSS.matchAll(/var\(--morning-([\w-]+),light-dark\(/g)].map((m) => m[1]))];
    expect(darkKitNames.length).toBeGreaterThan(0);
    for (const name of darkKitNames) {
      expect(bridgeMap.get(name)?.dark, `missing dark fallback for ${name} in view-bridge/types.ts`).toBeTruthy();
      expect(darkTokens.has(`--${name}`), `missing --${name} in app.css .dark`).toBe(true);
      const cssDark = resolveCssToken(darkTokens.get(`--${name}`)!, darkTokens, rootTokens);
      expect(normalizeCssValue(kitValues.dark.get(name)!), `dark value drift for --morning-${name} in kit/core/tokens.ts`).toBe(normalizeCssValue(cssDark));
    }
  });

  it("declares overscroll-behavior: none on html and body in app.css", () => {
    const stripped = cssSource.replace(/\/\*[\s\S]*?\*\//g, "");
    const baseMatch = /@layer\s+base\s*\{([\s\S]*?)\n\}/m.exec(stripped);
    expect(baseMatch, "missing @layer base block").not.toBeNull();
    const baseCSS = baseMatch![1];
    const htmlMatch = /(?:^|\n)\s*html\s*\{([^}]*)\}/.exec(baseCSS);
    const bodyMatch = /(?:^|\n)\s*body\s*\{([^}]*)\}/.exec(baseCSS);
    expect(htmlMatch?.[1], "html block in @layer base").toMatch(/\boverscroll-behavior\s*:\s*none\b/);
    expect(bodyMatch?.[1], "body block in @layer base").toMatch(/\boverscroll-behavior\s*:\s*none\b/);
  });

  it("pins exact semver versions for all web/package.json dependencies and devDependencies", () => {
    const pkg = JSON.parse(readFileSync(join(webRoot, "package.json"), "utf8")) as {
      dependencies?: Record<string, string>;
      devDependencies?: Record<string, string>;
    };
    const semverCore = String.raw`\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?`;
    const npmPkgName = String.raw`(?:@[a-z0-9-~][a-z0-9-._~]*\/)?[a-z0-9-~][a-z0-9-._~]*`;
    const exactVersionSpec = new RegExp(`^(?:npm:${npmPkgName}@)?${semverCore}$`);
    const isExactPinnedVersion = (version: string) => exactVersionSpec.test(version) && !/[\^~><*]|(?:^|@)(?:latest|next|beta|canary)$/i.test(version);

    for (const valid of [
      "7.1.2",
      "npm:typescript@7.1.2",
      "npm:@typescript/typescript6@6.0.2",
      "npm:typescript@7.1.0-rc.1",
    ]) {
      expect(isExactPinnedVersion(valid), `expected ${valid} to be accepted`).toBe(true);
    }
    for (const invalid of [
      "^7.1.2",
      "~6.0.2",
      "*",
      "latest",
      "next",
      "npm:typescript@^7.1.2",
      "npm:typescript@~6.0.2",
      "npm:typescript@latest",
      "npm:typescript@next",
      "npm:typescript@7.x",
      "npm:typescript",
      "file:../foo",
      "https://example.com/pkg.tgz",
    ]) {
      expect(isExactPinnedVersion(invalid), `expected ${invalid} to be rejected`).toBe(false);
    }

    const offenders: string[] = [];
    for (const [section, entries] of [
      ["dependencies", pkg.dependencies ?? {}],
      ["devDependencies", pkg.devDependencies ?? {}],
    ] as const) {
      for (const [name, version] of Object.entries(entries)) {
        if (!isExactPinnedVersion(version)) {
          offenders.push(`${section}.${name}=${version}`);
        }
      }
    }
    expect(Object.keys(pkg.dependencies ?? {}).length).toBeGreaterThan(0);
    expect(Object.keys(pkg.devDependencies ?? {}).length).toBeGreaterThan(0);
    expect(offenders).toEqual([]);
  });

  it("retains whitespace-nowrap on Button, Badge, StatusDot, and Th", () => {
    expect(buttonVariants().split(/\s+/)).toContain("whitespace-nowrap");
    expect(badgeVariants().split(/\s+/)).toContain("whitespace-nowrap");
    const view = render(
      <div>
        <Button>Action</Button>
        <Badge>Status</Badge>
        <StatusDot tone="success" label="Online" />
        <table>
          <thead>
            <tr>
              <Th>Column</Th>
            </tr>
          </thead>
        </table>
      </div>,
    );
    expect(screen.getByRole("button", { name: "Action" }).classList.contains("whitespace-nowrap")).toBe(true);
    expect(screen.getByText("Status").classList.contains("whitespace-nowrap")).toBe(true);
    expect(screen.getByText("Online").classList.contains("whitespace-nowrap")).toBe(true);
    expect(screen.getByRole("columnheader", { name: "Column" }).classList.contains("whitespace-nowrap")).toBe(true);
    view.unmount();
  });

  it("keeps composite composers single-bordered with a transparent, borderless, ringless inner textarea", async () => {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels") return ok({ items: [{ id: "ch_1", type: "discord", name: "Work", online: true }], pagination: {} });
      if (path === "/api/v1/channels/{channelID}") return ok({ id: "ch_1", type: "discord", name: "Work", online: true });
      if (path === "/api/v1/channels/{channelID}/tools") return ok({ online: true, items: [{ name: "message.send", readOnly: false }] });
      if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}") return ok({ id: "room", channelID: "ch_1", name: "Team" });
      if (path === "/api/v1/chat/config") return ok({ modelID: "m1" });
      return ok({ items: [], pagination: {} });
    }) as never);

    const renderComposer = async (initialPath: string, routePath: string, Component: typeof AssistantPage | typeof ChatPage, containerAttr: string) => {
      const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      query.setQueryData(["me"], { kind: "admin", admin: true });
      const root = createRootRoute();
      const route = createRoute({ getParentRoute: () => root, path: routePath, component: Component });
      const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: [initialPath] }) });
      const view = render(
        <QueryClientProvider client={query}>
          <TooltipProvider>
            <RouterProvider router={router} />
          </TooltipProvider>
        </QueryClientProvider>,
      );
      const textarea = (await screen.findByRole("textbox")) as HTMLTextAreaElement;
      const composer = textarea.closest<HTMLElement>(`[${containerAttr}]`);
      expect(composer, `${initialPath} composer container`).not.toBeNull();
      const outer = textarea.closest<HTMLElement>("[data-composer-shell]") ?? textarea.parentElement!;
      const classes = [...outer.classList, ...textarea.classList];
      return { outer, textarea, classes, unmount: view.unmount };
    };

    const assistant = await renderComposer("/assistant", "/assistant", AssistantPage, "data-assistant-composer");
    const assistantRules = await compileUtilities(assistant.classes);
    assertSingleBorderComposer(assistantRules, assistant.outer, assistant.textarea, "Assistant composer");
    assistant.unmount();

    const chat = await renderComposer("/chat/ch_1/room", "/chat/$channelID/$sessionID", ChatPage, "data-chat-composer");
    const chatRules = await compileUtilities(chat.classes);
    assertSingleBorderComposer(chatRules, chat.outer, chat.textarea, "Chat composer");
    chat.unmount();
  });

const VIEWPORT_BREAKPOINTS: Record<string, number> = {
  "": 0,
  sm: 640,
  md: 768,
  lg: 1024,
  xl: 1280,
  "2xl": 1536,
};

function parseContainerBreakpoint(prefix: string): { name: string; px: number } | null {
  const m = /^@\[(\d+)px\](?:\/([a-z0-9_-]+))?$/i.exec(prefix);
  if (!m) return null;
  return { px: Number(m[1]), name: m[2] ?? "" };
}

function parseMinViewportBreakpoint(prefix: string): number | null {
  if (Object.hasOwn(VIEWPORT_BREAKPOINTS, prefix)) return VIEWPORT_BREAKPOINTS[prefix];
  const m = /^min-\[(\d+)px\]$/i.exec(prefix);
  return m ? Number(m[1]) : null;
}

/**
 * Reports whether an items-start prefix applies at the same or broader breakpoint as a grid-cols-[23] prefix.
 * E.g., "" covers everything; "sm" covers "sm" and "md"; "md" does NOT cover "sm".
 */
function alignmentCoversGridBreakpoint(itemsPrefix: string, gridPrefix: string): boolean {
  if (itemsPrefix === "" || itemsPrefix === gridPrefix) return true;
  const itemsVp = parseMinViewportBreakpoint(itemsPrefix);
  const gridVp = parseMinViewportBreakpoint(gridPrefix);
  if (itemsVp !== null && gridVp !== null) return itemsVp <= gridVp;
  const itemsCq = parseContainerBreakpoint(itemsPrefix);
  const gridCq = parseContainerBreakpoint(gridPrefix);
  if (itemsCq && gridCq && itemsCq.name === gridCq.name) return itemsCq.px <= gridCq.px;
  return false;
}

function collectClassStringsFromExpr(expr: ts.Expression): string[] {
  const out: string[] = [];
  const visit = (node: ts.Node) => {
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
      out.push(node.text);
      return;
    }
    if (ts.isTemplateExpression(node)) {
      out.push(node.head.text);
      for (const span of node.templateSpans) {
        visit(span.expression);
        out.push(span.literal.text);
      }
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(expr);
  return out;
}

function extractJsxClassTokens(opening: ts.JsxOpeningLikeElement): string[] {
  const tokens: string[] = [];
  for (const prop of opening.attributes.properties) {
    if (!ts.isJsxAttribute(prop) || prop.name.getText() !== "className" || !prop.initializer) continue;
    if (ts.isStringLiteral(prop.initializer)) {
      tokens.push(...prop.initializer.text.split(/\s+/).filter(Boolean));
    } else if (ts.isJsxExpression(prop.initializer) && prop.initializer.expression) {
      for (const raw of collectClassStringsFromExpr(prop.initializer.expression)) {
        tokens.push(...raw.split(/\s+/).filter(Boolean));
      }
    }
  }
  return tokens;
}

function jsxTagName(tag: ts.JsxTagNameExpression): string {
  return tag.getText();
}

function hasDirectFieldChild(children: ts.NodeArray<ts.JsxChild>): boolean {
  const checkNode = (node: ts.Node): boolean => {
    if (ts.isJsxSelfClosingElement(node)) {
      return jsxTagName(node.tagName) === "Field";
    }
    if (ts.isJsxElement(node)) {
      const name = jsxTagName(node.openingElement.tagName);
      if (name === "Field") return true;
      if (name === "Fragment" || name === "React.Fragment") {
        return hasDirectFieldChild(node.children);
      }
      return false;
    }
    if (ts.isJsxFragment(node)) {
      return hasDirectFieldChild(node.children);
    }
    if (ts.isJsxExpression(node) && node.expression) {
      return checkExpr(node.expression);
    }
    return false;
  };

  const checkExpr = (expr: ts.Expression): boolean => {
    if (ts.isParenthesizedExpression(expr)) return checkExpr(expr.expression);
    if (ts.isJsxElement(expr) || ts.isJsxSelfClosingElement(expr) || ts.isJsxFragment(expr)) {
      return checkNode(expr);
    }
    if (ts.isConditionalExpression(expr)) {
      return checkExpr(expr.whenTrue) || checkExpr(expr.whenFalse);
    }
    if (ts.isBinaryExpression(expr)) {
      return checkExpr(expr.left) || checkExpr(expr.right);
    }
    if (ts.isCallExpression(expr)) {
      for (const arg of expr.arguments) {
        if (ts.isArrowFunction(arg) || ts.isFunctionExpression(arg)) {
          if (ts.isBlock(arg.body)) {
            let found = false;
            const walkReturns = (n: ts.Node) => {
              if (found) return;
              if (ts.isReturnStatement(n) && n.expression) {
                if (checkExpr(n.expression)) found = true;
                return;
              }
              if (ts.isFunctionLike(n)) return;
              ts.forEachChild(n, walkReturns);
            };
            walkReturns(arg.body);
            if (found) return true;
          } else if (checkExpr(arg.body)) {
            return true;
          }
        }
      }
    }
    return false;
  };

  for (const child of children) {
    if (checkNode(child)) return true;
  }
  return false;
}

/**
 * AST-based C2 check: inspects every JSX element (not just <div>) for grid-cols-2 / grid-cols-3
 * directly containing <Field>, and also verifies FormRow's gridClass definitions in ui/form.tsx.
 */
function findMultiColumnFieldGridOffenders(relPath: string, sourceText: string): string[] {
  const offenders: string[] = [];
  const sf = ts.createSourceFile(relPath, sourceText, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const gridColRe = /^(?:(.+):)?grid-cols-[23]$/;
  const itemsStartRe = /^(?:(.+):)?items-start$/;

  const checkTokenSet = (tokens: string[], pos: number, label: string) => {
    const gridPrefixes: string[] = [];
    const itemsPrefixes: string[] = [];
    for (const token of tokens) {
      const gm = gridColRe.exec(token);
      if (gm) gridPrefixes.push(gm[1] ?? "");
      const im = itemsStartRe.exec(token);
      if (im) itemsPrefixes.push(im[1] ?? "");
    }
    if (gridPrefixes.length === 0) return;
    const uncovered = gridPrefixes.filter(
      (gp) => !itemsPrefixes.some((ip) => alignmentCoversGridBreakpoint(ip, gp)),
    );
    if (uncovered.length > 0) {
      const { line } = sf.getLineAndCharacterOfPosition(pos);
      offenders.push(`${relPath}:${line + 1} (${label}: uncovered ${uncovered.map((p) => (p ? `${p}:grid-cols-*` : "grid-cols-*")).join(", ")})`);
    }
  };

  const visit = (node: ts.Node) => {
    if (ts.isFunctionDeclaration(node) && node.name?.text === "FormRow" && node.body) {
      const walkFormRow = (inner: ts.Node) => {
        if (ts.isStringLiteral(inner) || ts.isNoSubstitutionTemplateLiteral(inner)) {
          const tokens = inner.text.split(/\s+/).filter(Boolean);
          if (tokens.some((t) => gridColRe.test(t))) {
            checkTokenSet(tokens, inner.getStart(sf), "FormRow");
          }
        }
        ts.forEachChild(inner, walkFormRow);
      };
      walkFormRow(node.body);
    }

    if (ts.isJsxElement(node)) {
      if (hasDirectFieldChild(node.children)) {
        const tokens = extractJsxClassTokens(node.openingElement);
        checkTokenSet(tokens, node.openingElement.getStart(sf), `<${jsxTagName(node.openingElement.tagName)}>`);
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  return offenders;
}

const COLOR_UTILITY_RE = /^(?:[a-z0-9@[\]_./-]+:)*((?:bg|text|border|ring|fill|stroke)-(?!\[)[a-z][a-z0-9-]*)(?:\/\d+)?$/;

function collectColorUtilityCandidates(relPath: string, sourceText: string): Array<{ utility: string; line: number }> {
  const sf = ts.createSourceFile(
    relPath,
    sourceText,
    ts.ScriptTarget.Latest,
    true,
    relPath.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
  );
  const found: Array<{ utility: string; line: number }> = [];

  const isStyleContext = (node: ts.Node): boolean => {
    if (node.parent && ts.isPropertyAssignment(node.parent) && node.parent.name === node) {
      return false;
    }
    let cur: ts.Node | undefined = node.parent;
    while (cur) {
      if (ts.isJsxAttribute(cur) && /className$/i.test(cur.name.getText())) return true;
      if (ts.isCallExpression(cur)) {
        const callee = cur.expression.getText(sf);
        if (callee === "cn" || callee === "cva" || callee.endsWith(".cn")) return true;
      }
      if (ts.isVariableDeclaration(cur) && ts.isIdentifier(cur.name)) {
        if (/tokens$/i.test(cur.name.text)) return false;
        if (/(?:class|style|tone|badge|avatar|chip|pill|variant|surface|field)/i.test(cur.name.text)) {
          return true;
        }
      }
      if (ts.isFunctionDeclaration(cur) && cur.name && /(?:class|style|tone|badge|avatar|chip|variant|color)/i.test(cur.name.text)) {
        return true;
      }
      if (ts.isPropertyAssignment(cur) && /(?:class|className|badge|tone|dot|bg|border|text|ring|fill|stroke|avatar)/i.test(cur.name.getText(sf))) {
        return true;
      }
      cur = cur.parent;
    }
    return false;
  };

  const scanString = (text: string, pos: number) => {
    if (/[。，、；：！？\n]/.test(text)) return;
    const { line } = sf.getLineAndCharacterOfPosition(pos);
    for (const rawToken of text.split(/\s+/)) {
      const m = COLOR_UTILITY_RE.exec(rawToken);
      if (m) {
        found.push({ utility: m[1], line: line + 1 });
      }
    }
  };

  const visit = (node: ts.Node) => {
    if ((ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) && isStyleContext(node)) {
      scanString(node.text, node.getStart(sf));
    } else if (ts.isTemplateExpression(node) && isStyleContext(node)) {
      const headParts = node.head.text.split(/\s+/);
      if (!/\s$/.test(node.head.text)) headParts.pop();
      for (const part of headParts) {
        const m = COLOR_UTILITY_RE.exec(part);
        if (m) found.push({ utility: m[1], line: sf.getLineAndCharacterOfPosition(node.head.getStart(sf)).line + 1 });
      }
      for (const span of node.templateSpans) {
        visit(span.expression);
        const litParts = span.literal.text.split(/\s+/);
        if (!/^\s/.test(span.literal.text)) litParts.shift();
        if (!/\s$/.test(span.literal.text) && span !== node.templateSpans.at(-1)) litParts.pop();
        for (const part of litParts) {
          const m = COLOR_UTILITY_RE.exec(part);
          if (m) found.push({ utility: m[1], line: sf.getLineAndCharacterOfPosition(span.literal.getStart(sf)).line + 1 });
        }
      }
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  return found;
}

async function findUndeclaredColorUtilities(files: Array<{ rel: string; content: string }>): Promise<string[]> {
  const compiler = await compile(cssSource, {
    base: srcRoot,
    loadStylesheet: async (id: string) => {
      const p = join(webRoot, "node_modules", cssPackages[id] ?? id);
      return { path: p, base: dirname(p), content: readFileSync(p, "utf8") };
    },
  });
  const themeTokens = parseBlockTokens(cssSource, "@theme inline");
  const declaredColors = new Set(
    [...themeTokens.keys()].filter((k) => k.startsWith("--color-")).map((k) => k.slice("--color-".length)),
  );

  const occurrences = new Map<string, string[]>();
  for (const { rel, content } of files) {
    for (const { utility, line } of collectColorUtilityCandidates(rel, content)) {
      const list = occurrences.get(utility) ?? [];
      list.push(`${rel}:${line}`);
      occurrences.set(utility, list);
    }
  }

  const offenders: string[] = [];
  const uniqueUtilities = [...occurrences.keys()].sort();
  if (uniqueUtilities.length === 0) return offenders;

  const built = compiler.build(uniqueUtilities);
  for (const utility of uniqueUtilities) {
    const token = utility.replace(/^(?:bg|text|border|ring|fill|stroke)-/, "");
    if (declaredColors.has(token)) continue;
    const escaped = utility.replace(/([^a-zA-Z0-9_-])/g, "\\$1");
    const selectorRe = new RegExp(`\\.${escaped}(?:[\\s,:{]|$)`);
    if (!selectorRe.test(built)) {
      offenders.push(`${utility} (${occurrences.get(utility)!.slice(0, 3).join(", ")})`);
    }
  }
  return offenders;
}

  it("C1 & Consider #1: enforces top-aligned grid geometry on <Field> root and 496px container breakpoint on <FormRow>", async () => {
    const view = render(
      <FormRow cols={2}>
        <Field label="Slug" fieldKey="slug" hint="对应 /bots/<dir>/SOUL">
          {(p) => <Input {...p} />}
        </Field>
      </FormRow>,
    );
    const root = view.container.querySelector<HTMLElement>('[data-field="slug"]');
    expect(root).not.toBeNull();
    const classes = [...root!.classList];
    expect(classes).toContain("min-w-0");
    expect(classes).toContain("content-start");
    expect(classes).toContain("self-start");

    const rowGrid = root!.parentElement!;
    const rowClasses = [...rowGrid.classList];
    expect(rowClasses).toContain("items-start");
    expect(rowClasses).toContain("@[496px]:grid-cols-2");

    const rules = await compileUtilities([...classes, ...rowClasses]);
    const alignContent = cascadedValue(rules, root!, "align-content");
    const alignSelf = cascadedValue(rules, root!, "align-self");
    const alignItems = cascadedValue(rules, rowGrid, "align-items");
    expect(alignContent === "flex-start" || alignContent === "start", `align-content=${alignContent}`).toBe(true);
    expect(alignSelf === "flex-start" || alignSelf === "start", `align-self=${alignSelf}`).toBe(true);
    expect(alignItems === "flex-start" || alignItems === "start", `align-items=${alignItems}`).toBe(true);
    view.unmount();
  });

  it("C2: parses real JSX nesting, breakpoint coverage, and FormRow so multi-column grids directly containing <Field> always top-align", () => {
    const offenders: string[] = [];
    for (const file of collectSourceFiles(srcRoot)) {
      if (!file.endsWith(".tsx")) continue;
      const rel = relative(webRoot, file);
      const content = readFileSync(file, "utf8");
      offenders.push(...findMultiColumnFieldGridOffenders(rel, content));
    }
    expect(offenders).toEqual([]);

    expect(
      findMultiColumnFieldGridOffenders(
        "src/components/ui/form.tsx",
        `export function FormRow() { const gridClass = "grid gap-4 @[496px]:grid-cols-2"; return <div className={gridClass} />; }`,
      ).length,
    ).toBeGreaterThan(0);
    expect(
      findMultiColumnFieldGridOffenders(
        "src/components/settings/skills-panel.tsx",
        `export function X() { return <div className="grid gap-3 sm:grid-cols-2 md:items-start"><Field label="A">{() => null}</Field></div>; }`,
      ).length,
    ).toBeGreaterThan(0);
    expect(
      findMultiColumnFieldGridOffenders(
        "src/pages/example.tsx",
        `export function X() { return <section className="grid sm:grid-cols-2 gap-4"><Field label="A">{() => null}</Field></section>; }`,
      ).length,
    ).toBeGreaterThan(0);
    expect(
      findMultiColumnFieldGridOffenders(
        "src/pages/indirect.tsx",
        `export function X() { return <div className="grid grid-cols-2"><section><Field label="A">{() => null}</Field></section></div>; }`,
      ),
    ).toEqual([]);
    expect(
      findMultiColumnFieldGridOffenders(
        "src/pages/valid.tsx",
        `export function X() { return <section className="grid sm:grid-cols-2 sm:items-start gap-4"><Field label="A">{() => null}</Field></section>; }`,
      ),
    ).toEqual([]);
  });

  it("C3: validates all semantic color utility classes in production sources against @theme inline and Tailwind compilation", async () => {
    const themeTokens = parseBlockTokens(cssSource, "@theme inline");
    expect(themeTokens.has("--color-info")).toBe(false);
    expect(themeTokens.has("--color-info-soft")).toBe(false);
    expect(themeTokens.has("--color-surface")).toBe(false);

    const prodFiles = collectSourceFiles(srcRoot).map((file) => ({
      rel: relative(webRoot, file),
      content: readFileSync(file, "utf8"),
    }));
    const offenders = await findUndeclaredColorUtilities(prodFiles);
    expect(offenders).toEqual([]);

    const mutated = await findUndeclaredColorUtilities([
      {
        rel: "src/lib/bots.ts",
        content: `const AVATAR_STYLES = { sky: "border-option-6-bg bg-option-6-border text-option-6-fg" };`,
      },
      {
        rel: "src/pages/example.tsx",
        content: `export function X() { return <div className="bg-info-soft text-info bg-surface" />; }`,
      },
    ]);
    expect(mutated.some((m) => m.startsWith("bg-option-6-border"))).toBe(true);
    expect(mutated.some((m) => m.startsWith("bg-info-soft"))).toBe(true);
    expect(mutated.some((m) => m.startsWith("text-info"))).toBe(true);
    expect(mutated.some((m) => m.startsWith("bg-surface"))).toBe(true);
  });

  function collectAllTsFiles(dir: string): string[] {
    const out: string[] = [];
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const full = join(dir, entry.name);
      if (entry.isDirectory()) {
        out.push(...collectAllTsFiles(full));
      } else if (/\.(ts|tsx)$/.test(entry.name)) {
        out.push(full);
      }
    }
    return out;
  }

  function findSettingsFormShellImports(relPath: string, sourceText: string): string[] {
    const sf = ts.createSourceFile(
      relPath,
      sourceText,
      ts.ScriptTarget.Latest,
      true,
      relPath.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
    );
    const offenders: string[] = [];
    const checkSpecifier = (spec: string, pos: number) => {
      if (/(?:^|\/)settings-form-shell(?:\.[cm]?[jt]sx?)?$/.test(spec)) {
        const { line } = sf.getLineAndCharacterOfPosition(pos);
        offenders.push(`${relPath}:${line + 1} (${spec})`);
      }
    };
    const visit = (node: ts.Node) => {
      if (
        (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
        node.moduleSpecifier &&
        ts.isStringLiteral(node.moduleSpecifier)
      ) {
        checkSpecifier(node.moduleSpecifier.text, node.moduleSpecifier.getStart(sf));
      } else if (
        ts.isCallExpression(node) &&
        (node.expression.kind === ts.SyntaxKind.ImportKeyword || node.expression.getText(sf) === "require")
      ) {
        const arg = node.arguments[0];
        if (arg && ts.isStringLiteral(arg)) checkSpecifier(arg.text, arg.getStart(sf));
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
    return offenders;
  }

  const BASE_TABLE_ROW_TAGS = new Set(["tr", "td", "th", "TableRow", "MenuRow"]);

  function collectTableRowWrapperNamesFromSource(relPath: string, sourceText: string): string[] {
    const sf = ts.createSourceFile(relPath, sourceText, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    const names: string[] = [];

    const subtreeRendersTr = (root: ts.Node): boolean => {
      let found = false;
      const walk = (n: ts.Node) => {
        if (found) return;
        if (
          (ts.isJsxElement(n) && jsxTagName(n.openingElement.tagName) === "tr") ||
          (ts.isJsxSelfClosingElement(n) && jsxTagName(n.tagName) === "tr")
        ) {
          found = true;
          return;
        }
        ts.forEachChild(n, walk);
      };
      walk(root);
      return found;
    };

    const visit = (node: ts.Node) => {
      if (ts.isFunctionDeclaration(node) && node.name && node.body && /^[A-Z]/.test(node.name.text)) {
        if (subtreeRendersTr(node.body)) names.push(node.name.text);
      } else if (
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        /^[A-Z]/.test(node.name.text) &&
        node.initializer &&
        (ts.isArrowFunction(node.initializer) || ts.isFunctionExpression(node.initializer))
      ) {
        if (subtreeRendersTr(node.initializer.body)) names.push(node.name.text);
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
    return names;
  }

  function collectProjectTableRowTags(): Set<string> {
    const tags = new Set(BASE_TABLE_ROW_TAGS);
    for (const rel of ["components/ui/table.tsx", "components/object-list.tsx"]) {
      const full = join(srcRoot, rel);
      if (!existsSync(full)) continue;
      for (const name of collectTableRowWrapperNamesFromSource(`src/${rel}`, readFileSync(full, "utf8"))) {
        tags.add(name);
      }
    }
    return tags;
  }

  function findTableRowAfterInsetOffenders(
    relPath: string,
    sourceText: string,
    tableRowTags: ReadonlySet<string> = BASE_TABLE_ROW_TAGS,
  ): string[] {
    const sf = ts.createSourceFile(relPath, sourceText, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    const offenders: string[] = [];
    const visit = (node: ts.Node, inTableRow: boolean) => {
      const tag = ts.isJsxElement(node)
        ? jsxTagName(node.openingElement.tagName)
        : ts.isJsxSelfClosingElement(node)
          ? jsxTagName(node.tagName)
          : "";
      const nextInTableRow = inTableRow || tableRowTags.has(tag);
      if (nextInTableRow && (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node))) {
        const tokens = extractJsxClassTokens(node);
        if (tokens.some((token) => token.includes("after:inset-0"))) {
          const { line } = sf.getLineAndCharacterOfPosition(node.getStart(sf));
          offenders.push(`${relPath}:${line + 1} (<${jsxTagName(node.tagName)}>)`);
        }
      }
      ts.forEachChild(node, (child) => visit(child, nextInTableRow));
    };
    visit(sf, false);
    return offenders;
  }

  const DOC_WIDTH_TOKEN_RE = /^(?:[a-z0-9@[\]_./-]+:)*max-w-\(--doc-width\)$/;
  const HORIZONTAL_PADDING_RE = /^(?:[a-z0-9@[\]_./-]+:)*(?:px|pl|pr|ps|pe|p)-(?!(?:0(?:px)?|\[0(?:px)?\])$)\S+$/;

  function isDocWidthCheckRelevantToken(token: string): boolean {
    return DOC_WIDTH_TOKEN_RE.test(token) || token === "box-content" || HORIZONTAL_PADDING_RE.test(token);
  }

  function dedupeBranches(branches: string[][]): string[][] {
    const seen = new Map<string, string[]>();
    for (const branch of branches) {
      const unique = [...new Set(branch)].sort();
      const key = unique.join(" ");
      if (!seen.has(key)) seen.set(key, unique);
    }
    return [...seen.values()];
  }

  function combineBranches(left: string[][], right: string[][]): string[][] {
    const combined: string[][] = [];
    for (const a of left) {
      for (const b of right) {
        combined.push([...a, ...b]);
      }
    }
    return dedupeBranches(combined);
  }

  function tokenizeClassText(text: string, keepToken: (token: string) => boolean): string[] {
    return text.split(/\s+/).filter((token) => token.length > 0 && keepToken(token));
  }

  function expandClassExprBranches(expr: ts.Expression, keepToken: (token: string) => boolean): string[][] {
    if (
      ts.isParenthesizedExpression(expr) ||
      ts.isAsExpression(expr) ||
      ts.isSatisfiesExpression(expr) ||
      ts.isNonNullExpression(expr)
    ) {
      return expandClassExprBranches(expr.expression, keepToken);
    }
    if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
      return [tokenizeClassText(expr.text, keepToken)];
    }
    if (ts.isTemplateExpression(expr)) {
      let branches: string[][] = [tokenizeClassText(expr.head.text, keepToken)];
      for (const span of expr.templateSpans) {
        branches = combineBranches(branches, expandClassExprBranches(span.expression, keepToken));
        branches = combineBranches(branches, [tokenizeClassText(span.literal.text, keepToken)]);
      }
      return branches;
    }
    if (ts.isConditionalExpression(expr)) {
      return dedupeBranches([
        ...expandClassExprBranches(expr.whenTrue, keepToken),
        ...expandClassExprBranches(expr.whenFalse, keepToken),
      ]);
    }
    if (ts.isBinaryExpression(expr)) {
      const op = expr.operatorToken.kind;
      if (op === ts.SyntaxKind.AmpersandAmpersandToken) {
        return dedupeBranches([[], ...expandClassExprBranches(expr.right, keepToken)]);
      }
      if (op === ts.SyntaxKind.BarBarToken || op === ts.SyntaxKind.QuestionQuestionToken) {
        return dedupeBranches([
          ...expandClassExprBranches(expr.left, keepToken),
          ...expandClassExprBranches(expr.right, keepToken),
        ]);
      }
      if (op === ts.SyntaxKind.PlusToken) {
        return combineBranches(
          expandClassExprBranches(expr.left, keepToken),
          expandClassExprBranches(expr.right, keepToken),
        );
      }
      return [[]];
    }
    if (ts.isCallExpression(expr)) {
      let branches: string[][] = [[]];
      for (const arg of expr.arguments) {
        const inner = ts.isSpreadElement(arg) ? arg.expression : arg;
        branches = combineBranches(branches, expandClassExprBranches(inner, keepToken));
      }
      return branches;
    }
    if (ts.isArrayLiteralExpression(expr)) {
      let branches: string[][] = [[]];
      for (const el of expr.elements) {
        const inner = ts.isSpreadElement(el) ? el.expression : el;
        branches = combineBranches(branches, expandClassExprBranches(inner, keepToken));
      }
      return branches;
    }
    if (ts.isObjectLiteralExpression(expr)) {
      let branches: string[][] = [[]];
      for (const prop of expr.properties) {
        if (ts.isPropertyAssignment(prop)) {
          const keyText =
            ts.isStringLiteral(prop.name) || ts.isNoSubstitutionTemplateLiteral(prop.name)
              ? prop.name.text
              : ts.isIdentifier(prop.name)
                ? prop.name.text
                : "";
          const keyTokens = tokenizeClassText(keyText, keepToken);
          if (keyTokens.length > 0) {
            branches = combineBranches(branches, [[], keyTokens]);
          }
        }
      }
      return branches;
    }
    return [[]];
  }

  function extractJsxClassBranches(
    opening: ts.JsxOpeningLikeElement,
    keepToken: (token: string) => boolean,
  ): string[][] {
    let branches: string[][] = [[]];
    for (const prop of opening.attributes.properties) {
      if (!ts.isJsxAttribute(prop) || prop.name.getText() !== "className" || !prop.initializer) continue;
      if (ts.isStringLiteral(prop.initializer)) {
        branches = combineBranches(branches, [tokenizeClassText(prop.initializer.text, keepToken)]);
      } else if (ts.isJsxExpression(prop.initializer) && prop.initializer.expression) {
        branches = combineBranches(branches, expandClassExprBranches(prop.initializer.expression, keepToken));
      }
    }
    return branches;
  }

  function findDocWidthHorizontalPaddingOffenders(relPath: string, sourceText: string): string[] {
    const sf = ts.createSourceFile(relPath, sourceText, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    const offenders: string[] = [];
    const visit = (node: ts.Node) => {
      if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
        const branches = extractJsxClassBranches(node, isDocWidthCheckRelevantToken);
        const badPadding = new Set<string>();
        for (const tokens of branches) {
          const hasDocWidth = tokens.some((token) => DOC_WIDTH_TOKEN_RE.test(token));
          const hasBoxContent = tokens.includes("box-content");
          if (hasDocWidth && !hasBoxContent) {
            for (const token of tokens) {
              if (HORIZONTAL_PADDING_RE.test(token)) badPadding.add(token);
            }
          }
        }
        if (badPadding.size > 0) {
          const { line } = sf.getLineAndCharacterOfPosition(node.getStart(sf));
          offenders.push(`${relPath}:${line + 1} (${[...badPadding].join(", ")})`);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
    return offenders;
  }

  function readJsxAttrStringValue(attr: ts.JsxAttribute): string | undefined {
    if (!attr.initializer) return undefined;
    if (ts.isStringLiteral(attr.initializer)) return attr.initializer.text;
    if (ts.isJsxExpression(attr.initializer) && attr.initializer.expression) {
      const expr = attr.initializer.expression;
      if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) return expr.text;
    }
    return undefined;
  }

  function readJsxAttrBoolValue(attr: ts.JsxAttribute): boolean | undefined {
    if (!attr.initializer) return true;
    if (ts.isJsxExpression(attr.initializer) && attr.initializer.expression) {
      if (attr.initializer.expression.kind === ts.SyntaxKind.FalseKeyword) return false;
      if (attr.initializer.expression.kind === ts.SyntaxKind.TrueKeyword) return true;
    }
    return undefined;
  }

  function findSearchInputAutoTextOffenders(relPath: string, sourceText: string): string[] {
    const sf = ts.createSourceFile(relPath, sourceText, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    const offenders: string[] = [];
    const visit = (node: ts.Node) => {
      if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
        const tag = jsxTagName(node.tagName);
        if (tag === "input" || tag === "Input") {
          const attrs = new Map<string, ts.JsxAttribute>();
          for (const prop of node.attributes.properties) {
            if (ts.isJsxAttribute(prop)) attrs.set(prop.name.getText(sf), prop);
          }
          const typeAttr = attrs.get("type");
          if (typeAttr && readJsxAttrStringValue(typeAttr) === "search") {
            const missing: string[] = [];
            const capAttr = attrs.get("autoCapitalize");
            if (!capAttr || readJsxAttrStringValue(capAttr) !== "none") missing.push('autoCapitalize="none"');
            const corAttr = attrs.get("autoCorrect");
            if (!corAttr || readJsxAttrStringValue(corAttr) !== "off") missing.push('autoCorrect="off"');
            const spellAttr = attrs.get("spellCheck");
            if (!spellAttr || readJsxAttrBoolValue(spellAttr) !== false) missing.push("spellCheck={false}");
            if (missing.length > 0) {
              const { line } = sf.getLineAndCharacterOfPosition(node.getStart(sf));
              offenders.push(`${relPath}:${line + 1} (<${tag}> missing ${missing.join(", ")})`);
            }
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
    return offenders;
  }

  it("enforces a single canonical Settings skeleton module (no parallel settings-form-shell)", () => {
    const legacyShellPath = join(srcRoot, "components/settings/settings-form-shell.tsx");
    expect(existsSync(legacyShellPath), "settings-form-shell.tsx must be deleted").toBe(false);

    const parallelShellFiles = readdirSync(join(srcRoot, "components/settings")).filter((name) =>
      /form-shell/i.test(name),
    );
    expect(parallelShellFiles).toEqual([]);

    const offenders: string[] = [];
    for (const file of collectAllTsFiles(srcRoot)) {
      const rel = relative(webRoot, file);
      const content = readFileSync(file, "utf8");
      offenders.push(...findSettingsFormShellImports(rel, content));
    }
    expect(offenders).toEqual([]);

    expect(
      findSettingsFormShellImports(
        "src/pages/example.tsx",
        `import { SettingsFormShell } from "@/components/settings/settings-form-shell";`,
      ).length,
    ).toBe(1);
    expect(
      findSettingsFormShellImports(
        "src/pages/valid.tsx",
        `import { SettingsDedicatedFormPage } from "@/components/settings/settings-page-layout";`,
      ),
    ).toEqual([]);
  });

  it("forbids after:inset-0 inside table rows (<tr> and table-row wrapper components) across production TSX sources", () => {
    const tableRowTags = collectProjectTableRowTags();
    expect(tableRowTags.has("MenuRow")).toBe(true);
    const offenders: string[] = [];
    for (const file of collectSourceFiles(srcRoot)) {
      if (!file.endsWith(".tsx")) continue;
      const rel = relative(webRoot, file);
      const content = readFileSync(file, "utf8");
      offenders.push(...findTableRowAfterInsetOffenders(rel, content, tableRowTags));
    }
    expect(offenders).toEqual([]);

    expect(
      findTableRowAfterInsetOffenders(
        "src/pages/bad-table.tsx",
        `export function T() { return <table><tbody><tr className="relative"><td><a className="after:absolute after:inset-0">Row</a></td></tr></tbody></table>; }`,
        tableRowTags,
      ).length,
    ).toBe(1);
    expect(
      findTableRowAfterInsetOffenders(
        "src/components/settings/bad-menu-row.tsx",
        `export function T() { return <table><tbody><MenuRow><td><a className="after:absolute after:inset-0">Key</a></td></MenuRow></tbody></table>; }`,
        tableRowTags,
      ).length,
    ).toBe(1);
    expect(
      findTableRowAfterInsetOffenders(
        "src/pages/bad-table-row.tsx",
        `export function T() { return <TableRow><a className="after:inset-0">Row</a></TableRow>; }`,
        tableRowTags,
      ).length,
    ).toBe(1);
    const discovered = new Set([
      ...tableRowTags,
      ...collectTableRowWrapperNamesFromSource(
        "src/components/ui/table.tsx",
        `export function CustomGridRow(props: any) { return <tr {...props} />; }`,
      ),
    ]);
    expect(
      findTableRowAfterInsetOffenders(
        "src/pages/bad-custom-row.tsx",
        `export function T() { return <CustomGridRow><a className="after:inset-0">Row</a></CustomGridRow>; }`,
        discovered,
      ).length,
    ).toBe(1);
    expect(
      findTableRowAfterInsetOffenders(
        "src/components/ok-list.tsx",
        `export function L() { return <ul><li className="relative"><a className="after:absolute after:inset-0">Item</a></li></ul>; }`,
        tableRowTags,
      ),
    ).toEqual([]);
  });

  it("forbids border-box horizontal padding on max-w-(--doc-width) containers in settings and pages", () => {
    const offenders: string[] = [];
    for (const dir of [join(srcRoot, "components/settings"), join(srcRoot, "pages")]) {
      for (const file of collectSourceFiles(dir)) {
        if (!file.endsWith(".tsx")) continue;
        const rel = relative(webRoot, file);
        const content = readFileSync(file, "utf8");
        offenders.push(...findDocWidthHorizontalPaddingOffenders(rel, content));
      }
    }
    expect(offenders).toEqual([]);

    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/bad.tsx",
        `export function X() { return <div className="mx-auto w-full max-w-(--doc-width) px-4 docked:px-8" />; }`,
      ).length,
    ).toBe(1);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/bad-p.tsx",
        `export function X() { return <div className="mx-auto w-full max-w-(--doc-width) p-4" />; }`,
      ).length,
    ).toBe(1);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/bad-fractional-px.tsx",
        `export function X() { return <div className="mx-auto w-full max-w-(--doc-width) px-0.5" />; }`,
      ).length,
    ).toBe(1);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/bad-fractional-p.tsx",
        `export function X() { return <div className="mx-auto w-full max-w-(--doc-width) p-0.5" />; }`,
      ).length,
    ).toBe(1);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/bad-split-box-content.tsx",
        `export function X({ cond }: { cond: boolean }) { return <div className={cond ? "mx-auto max-w-(--doc-width) px-6" : "mx-auto box-content max-w-(--doc-width)"} />; }`,
      ).length,
    ).toBe(1);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/bad-cn-branch.tsx",
        `export function X({ compact }: { compact: boolean }) { return <div className={cn("mx-auto max-w-(--doc-width)", compact ? "px-0.5" : "box-content px-6")} />; }`,
      ).length,
    ).toBe(1);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/good-ternary-mutually-exclusive.tsx",
        `export function X({ empty }: { empty: boolean }) { return <div className={empty ? "mx-auto flex w-full max-w-(--doc-width)" : "flex min-h-0 flex-1 px-4"} />; }`,
      ),
    ).toEqual([]);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/good-zero-padding.tsx",
        `export function X() { return <div className="mx-auto w-full max-w-(--doc-width) px-0 p-0" />; }`,
      ),
    ).toEqual([]);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/good-calc.tsx",
        `export function X() { return <div className="mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) py-6 docked:w-[calc(100%-3rem)]" />; }`,
      ),
    ).toEqual([]);
    expect(
      findDocWidthHorizontalPaddingOffenders(
        "src/pages/good-box-content.tsx",
        `export function X() { return <div className="mx-auto box-content max-w-(--doc-width) px-6 py-7 sm:px-10" />; }`,
      ),
    ).toEqual([]);
  });

  it("guards FormSection, FormAdvancedSection, and SettingsPageContent against CSS Grid track overflow with grid-cols-[minmax(0,1fr)]", async () => {
    const view = render(
      <SettingsPageContent>
        <FormSection title="Preview">
          <pre>wide-content</pre>
        </FormSection>
        <FormAdvancedSection title="Advanced" defaultOpen>
          <pre>wide-advanced</pre>
        </FormAdvancedSection>
      </SettingsPageContent>,
    );

    const pageBody = view.container.querySelector<HTMLElement>("[data-settings-page-body]");
    expect(pageBody).not.toBeNull();
    expect([...pageBody!.classList]).toContain("min-w-0");
    expect([...pageBody!.classList]).toContain("grid-cols-[minmax(0,1fr)]");

    const section = view.container.querySelector<HTMLElement>("section");
    expect(section).not.toBeNull();
    expect([...section!.classList]).toContain("min-w-0");
    expect([...section!.classList]).toContain("grid-cols-[minmax(0,1fr)]");

    const advancedBody = view.container.querySelector<HTMLElement>("details > div");
    expect(advancedBody).not.toBeNull();
    expect([...advancedBody!.classList]).toContain("min-w-0");
    expect([...advancedBody!.classList]).toContain("grid-cols-[minmax(0,1fr)]");

    const rules = await compileUtilities(["grid-cols-[minmax(0,1fr)]"]);
    const gridTemplate = cascadedValue(rules, pageBody!, "grid-template-columns");
    expect(gridTemplate?.replace(/\s+/g, "")).toBe("minmax(0,1fr)");
    view.unmount();
  });

  it('requires macOS auto-text guards (autoCapitalize="none", autoCorrect="off", spellCheck={false}) on all type="search" inputs', () => {
    const offenders: string[] = [];
    for (const file of collectSourceFiles(srcRoot)) {
      if (!file.endsWith(".tsx")) continue;
      const rel = relative(webRoot, file);
      const content = readFileSync(file, "utf8");
      offenders.push(...findSearchInputAutoTextOffenders(rel, content));
    }
    expect(offenders).toEqual([]);

    expect(
      findSearchInputAutoTextOffenders(
        "src/components/bad-search.tsx",
        `export function S() { return <Input type="search" placeholder="Find" />; }`,
      ),
    ).toEqual([
      'src/components/bad-search.tsx:1 (<Input> missing autoCapitalize="none", autoCorrect="off", spellCheck={false})',
    ]);
    expect(
      findSearchInputAutoTextOffenders(
        "src/components/bad-raw.tsx",
        `export function S() { return <input type="search" autoCapitalize="none" spellCheck={false} />; }`,
      ),
    ).toEqual(['src/components/bad-raw.tsx:1 (<input> missing autoCorrect="off")']);
    expect(
      findSearchInputAutoTextOffenders(
        "src/components/good-search.tsx",
        `export function S() { return <Input type="search" autoCapitalize="none" autoCorrect="off" spellCheck={false} />; }`,
      ),
    ).toEqual([]);
  });

  it("enforces unified 228px subnav token (w-subnav), bg-sidebar, border-border-subtle, and 52px topbar left-align baseline", () => {
    const subnavFiles = [
      "components/automations/automation-shell.tsx",
      "components/library/library-shell.tsx",
      "components/entities/directory-rail.tsx",
      "components/settings/settings-surface.tsx",
      "pages/assistant.tsx",
    ];
    for (const rel of subnavFiles) {
      const content = readFileSync(join(srcRoot, rel), "utf8");
      expect(content, `${rel} must consume w-subnav`).toContain("w-subnav");
      expect(content, `${rel} must use border-border-subtle`).toContain("border-border-subtle");
      expect(content, `${rel} must not hardcode legacy 216px rail width`).not.toContain("w-[216px]");
      expect(content, `${rel} must not hardcode legacy 208px rail width`).not.toContain("w-[208px]");
      expect(content, `${rel} must not use translucent bg-sidebar/60 on subnav`).not.toContain("bg-sidebar/60");
    }
    const pageHeaderSource = readFileSync(join(srcRoot, "components/layout/page.tsx"), "utf8");
    expect(pageHeaderSource).toContain("pl-3");
    expect(pageHeaderSource).toContain("gap-1.5");
    expect(pageHeaderSource).toContain("px-1.5");
  });

  it("enforces inline document mention chip align-middle and single-layer prose -1.5px midline lift", () => {
    const chipSource = readFileSync(join(srcRoot, "components/entity-mention-chip.tsx"), "utf8");
    const chipSpan = chipSource.slice(chipSource.indexOf("data-mention-kind={kind}"), chipSource.indexOf("data-mention-kind={kind}") + 400);
    expect(chipSpan).toContain("align-middle");
    expect(chipSpan).not.toContain("align-baseline");

    const editorSource = readFileSync(join(srcRoot, "components/library/markdown-editor.tsx"), "utf8");
    const portalIdx = editorSource.indexOf('setAttribute("data-mention-portal"');
    const portalSnippet = editorSource.slice(portalIdx, portalIdx + 220);
    expect(portalSnippet).toContain("align-middle");
    expect(portalSnippet).not.toContain("align-baseline");

    expect(cssSource).toMatch(
      /\.prose-document \[data-mention-kind\],\s*\.prose-morning \[data-mention-kind\]\s*\{[^}]*vertical-align:\s*middle;[^}]*position:\s*relative;[^}]*top:\s*-1\.5px;/,
    );
    const portalCssMatch = /\.prose-document \[data-mention-portal\],\s*\.prose-morning \[data-mention-portal\]\s*\{([^}]*)\}/.exec(cssSource);
    expect(portalCssMatch).not.toBeNull();
    expect(portalCssMatch?.[1]).toContain("vertical-align: middle");
    expect(portalCssMatch?.[1]).not.toContain("top:");
  });

  it("enforces append-only Style D BotAvatar preset IDs, integer-grid viewBoxes, paired swatch rules, and zero SVG blur filters", () => {
    expect(BOT_AVATAR_MASCOTS.slice(0, 16)).toEqual([
      "fox",
      "cat",
      "bear",
      "rabbit",
      "dog",
      "koala",
      "penguin",
      "duck",
      "owl",
      "frog",
      "octopus",
      "ghost",
      "cloud",
      "sun",
      "mushroom",
      "robot",
    ]);
    expect(BOT_AVATAR_COLORS.slice(0, 10)).toEqual([
      "sand",
      "peach",
      "rose",
      "lavender",
      "sky",
      "teal",
      "mint",
      "slate",
      "cocoa",
      "charcoal",
    ]);
    for (const mascot of BOT_AVATAR_MASCOTS) {
      const shapes = BOT_AVATAR_SHAPES[mascot];
      expect(shapes.length, `empty shape list for ${mascot}`).toBeGreaterThan(0);
      for (const shape of shapes) {
        expect(shape.tag === "path" || shape.tag === "rect", `disallowed SVG tag for ${mascot}`).toBe(true);
      }
    }
    for (const color of BOT_AVATAR_COLORS) {
      expect(cssSource, `missing light swatch rule for ${color}`).toContain(`[data-bot-avatar-bg="${color}"]`);
      expect(cssSource, `missing dark swatch rule for ${color}`).toContain(`.dark [data-bot-avatar-bg="${color}"]`);
    }
    expect(cssSource).toContain("[data-bot-avatar-bg]::after");
    expect(cssSource).toContain(".dark [data-bot-avatar-bg]::after");
    expect(cssSource).not.toContain("bot-avatar-detail");
    const avatarSource = readFileSync(join(srcRoot, "components/bots/bot-avatar.tsx"), "utf8");
    const shapesSource = readFileSync(join(srcRoot, "lib/bot-avatar-shapes.ts"), "utf8");
    const promptEditorSource = readFileSync(join(srcRoot, "components/assistant-prompt-editor.tsx"), "utf8");
    expect(avatarSource).toContain("BOT_AVATAR_XS_VIEWBOX");
    expect(avatarSource).toContain("BOT_AVATAR_VIEWBOX");
    expect(promptEditorSource).toContain("BOT_AVATAR_PILL_VIEWBOX");
    expect(avatarSource).not.toContain("feGaussianBlur");
    expect(shapesSource).not.toContain("feGaussianBlur");
  });
});
