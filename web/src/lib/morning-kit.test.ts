// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { compile } from "tailwindcss";
import { describe, expect, it } from "vitest";
import { PLUGIN_THEME_TOKENS } from "@/lib/plugin-session";

const webRoot = join(dirname(fileURLToPath(import.meta.url)), "../..");
const repoRoot = join(webRoot, "..");
const kitCSS = readFileSync(join(repoRoot, "internal/base/pluginview/kit.css"), "utf8");
const channelBaseCSS = readFileSync(join(repoRoot, "internal/base/pluginview/channel_base.css"), "utf8");
const appCSS = readFileSync(join(webRoot, "src/app.css"), "utf8");

const LAYER_ORDER = "@layer morning-base, theme, base, morning-kit, components, utilities;";

const STABLE_MORNING_TOKENS = [
  "background",
  "foreground",
  "muted",
  "muted-foreground",
  "faint",
  "card",
  "card-foreground",
  "popover",
  "popover-foreground",
  "border",
  "border-subtle",
  "input",
  "ring",
  "hover",
  "active",
  "selected",
  "primary",
  "primary-foreground",
  "primary-soft",
  "destructive",
  "destructive-foreground",
  "destructive-soft",
  "success",
  "success-soft",
  "warning",
  "warning-soft",
  "scrim",
  "mark",
  "shadow-popover",
  "shadow-dialog",
  "radius-control",
  "radius-card",
  "radius-dialog",
] as const;

type ParsedRule = {
  selector: string;
  layer: number;
  order: number;
  declarations: Map<string, string>;
};

function parseCascade(cssText: string): { layers: string[]; rules: ParsedRule[] } {
  const text = cssText.replace(/\/\*[\s\S]*?\*\//g, "");
  const layers: string[] = [];
  const rules: ParsedRule[] = [];
  let order = 0;

  function ensureLayer(name: string): number {
    const idx = layers.indexOf(name);
    if (idx >= 0) return idx;
    layers.push(name);
    return layers.length - 1;
  }

  function addDecl(map: Map<string, string>, raw: string) {
    const colon = raw.indexOf(":");
    if (colon <= 0) return;
    const prop = raw.slice(0, colon).trim().toLowerCase();
    const val = raw.slice(colon + 1).trim();
    if (!prop || !val) return;
    map.set(prop, val);
    if (prop === "background") {
      map.set("background-color", val);
    }
    if (prop === "padding") {
      const parts = val.split(/\s+/);
      const inlinePad = parts.length === 1 ? parts[0] : parts[1];
      if (inlinePad) map.set("padding-inline", inlinePad);
    }
  }

  function parseRule(selector: string, from: number, layer: number, applies: boolean): number {
    let i = from;
    let start = from;
    const declarations = new Map<string, string>();
    while (i < text.length) {
      const ch = text[i];
      if (ch === "}") {
        const tail = text.slice(start, i).trim();
        if (tail) addDecl(declarations, tail);
        if (applies && declarations.size > 0) {
          rules.push({ selector, layer, order: order++, declarations });
        }
        return i + 1;
      }
      if (ch === ";") {
        addDecl(declarations, text.slice(start, i).trim());
        start = ++i;
        continue;
      }
      if (ch === "{") {
        i = parseBlock(i + 1, layer, false);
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
        const stmt = text.slice(start, i).trim();
        const orderDecl = /^@layer\s+([^{]+)$/.exec(stmt);
        if (orderDecl) {
          for (const name of orderDecl[1].split(",").map((s) => s.trim())) {
            if (name) ensureLayer(name);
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
      const layerBlock = /^@layer\s+([\w-]+)$/.exec(prelude);
      if (layerBlock) {
        i = parseBlock(i + 1, ensureLayer(layerBlock[1]), applies);
      } else if (prelude.startsWith("@media") || prelude.startsWith("@supports") || prelude.startsWith("@keyframes") || prelude.startsWith("@property")) {
        i = parseBlock(i + 1, layer, false);
      } else if (prelude.startsWith("@")) {
        i = parseBlock(i + 1, layer, false);
      } else {
        i = parseRule(prelude, i + 1, layer, applies);
      }
      start = i;
    }
    return i;
  }

  parseBlock(0, Number.POSITIVE_INFINITY, true);
  return { layers, rules };
}

function splitPseudoElement(selector: string): { base: string; pseudo?: string } {
  const match = /^(.*?)(::[a-z-]+)$/i.exec(selector.trim());
  if (!match) return { base: selector.trim() };
  return { base: match[1].trim(), pseudo: match[2].toLowerCase() };
}

function selectorMatchesElement(el: Element, selector: string, pseudo?: string): boolean {
  const split = splitPseudoElement(selector);
  if (split.pseudo !== pseudo) return false;
  if (split.base.includes("::")) return false;
  try {
    return el.matches(split.base);
  } catch {
    return false;
  }
}

function specificityOf(selector: string): [number, number, number] {
  const split = splitPseudoElement(selector);
  const pseudoTag = split.pseudo ? 1 : 0;
  if (/^:where\([\s\S]*\)$/.test(split.base)) {
    return [0, 0, pseudoTag];
  }
  const ids = (split.base.match(/#[\w-]+/g) ?? []).length;
  const classes = (split.base.match(/\.[\w\\/-]+|\[[^\]]+\]|:(?!where\b|not\b|is\b)[\w-]+/g) ?? []).length;
  const tags = (split.base.match(/(?:^|[\s>+~])([a-z][a-z0-9-]*)/gi) ?? []).length;
  return [ids, classes, tags + pseudoTag];
}

function compareSpecificity(a: [number, number, number], b: [number, number, number]): number {
  return a[0] - b[0] || a[1] - b[1] || a[2] - b[2];
}

function resolveCascaded(rules: ParsedRule[], el: Element, property: string, pseudo?: string): string | undefined {
  const matched = rules
    .filter((r) => r.declarations.has(property) && selectorMatchesElement(el, r.selector, pseudo))
    .sort((a, b) => a.layer - b.layer || compareSpecificity(specificityOf(a.selector), specificityOf(b.selector)) || a.order - b.order);
  return matched.at(-1)?.declarations.get(property);
}

describe("morning-kit tokens and CSS cascade precedence", () => {
  it("keeps all 33 stable semantic tokens in PLUGIN_THEME_TOKENS and app.css, and uses only those 33 in kit.css", () => {
    expect(STABLE_MORNING_TOKENS).toHaveLength(33);
    const stableSet = new Set<string>(STABLE_MORNING_TOKENS);
    const exportedNames = new Set(PLUGIN_THEME_TOKENS.map(([name]) => name));
    for (const token of STABLE_MORNING_TOKENS) {
      expect(exportedNames.has(token), `PLUGIN_THEME_TOKENS missing --${token}`).toBe(true);
      expect(appCSS.includes(`--${token}:`), `app.css missing --${token}`).toBe(true);
    }

    const usedTokens = [...kitCSS.matchAll(/--morning-([a-z0-9-]+)/g)].map((m) => m[1]);
    expect(usedTokens.length).toBeGreaterThan(0);
    for (const token of usedTokens) {
      expect(stableSet.has(token), `kit.css referenced non-stable token --morning-${token}`).toBe(true);
    }
    expect(kitCSS).not.toContain("--morning-info");
    expect(kitCSS).not.toContain("--morning-border-strong");
  });

  it("places @layer morning-kit above Tailwind @layer base preflight and below @layer utilities and unlayered CSS", async () => {
    const compiler = await compile('@import "tailwindcss";', {
      base: join(webRoot, "src"),
      loadStylesheet: async (id: string) => {
        const target = id === "tailwindcss" ? "tailwindcss/index.css" : id;
        const full = join(webRoot, "node_modules", target);
        return { path: full, base: dirname(full), content: readFileSync(full, "utf8") };
      },
    });
    const tailwindCSS = compiler.build(["bg-emerald-600", "px-6", "rounded-xl"]);
    const authorUnlayeredCSS = `
      .custom-btn {
        background-color: rgb(1, 2, 3);
        padding-inline: 24px;
      }
    `;

    const fullDocumentCSS = [
      LAYER_ORDER,
      channelBaseCSS,
      kitCSS,
      tailwindCSS,
      authorUnlayeredCSS,
    ].join("\n");

    const { layers, rules } = parseCascade(fullDocumentCSS);
    expect(layers.slice(0, 6)).toEqual([
      "morning-base",
      "theme",
      "base",
      "morning-kit",
      "components",
      "utilities",
    ]);

    const primaryBtn = document.createElement("button");
    primaryBtn.className = "mk-btn";
    primaryBtn.dataset.variant = "primary";
    expect(resolveCascaded(rules, primaryBtn, "background-color")).toContain("var(--morning-primary");
    expect(resolveCascaded(rules, primaryBtn, "padding-inline")).toBe("12px");

    const utilityBtn = document.createElement("button");
    utilityBtn.className = "mk-btn bg-emerald-600 px-6 rounded-xl";
    utilityBtn.dataset.variant = "primary";
    expect(resolveCascaded(rules, utilityBtn, "background-color")).toContain("emerald-600");
    expect(resolveCascaded(rules, utilityBtn, "padding-inline")).not.toBe("12px");

    const unlayeredBtn = document.createElement("button");
    unlayeredBtn.className = "mk-btn bg-emerald-600 px-6 custom-btn";
    unlayeredBtn.dataset.variant = "primary";
    expect(resolveCascaded(rules, unlayeredBtn, "background-color")).toBe("rgb(1, 2, 3)");
    expect(resolveCascaded(rules, unlayeredBtn, "padding-inline")).toBe("24px");

    const kitCascade = parseCascade(`${LAYER_ORDER}\n${kitCSS}`);
    const morningBaseLayer = kitCascade.layers.indexOf("morning-base");
    const morningKitLayer = kitCascade.layers.indexOf("morning-kit");
    expect(morningBaseLayer).toBeGreaterThanOrEqual(0);
    expect(morningKitLayer).toBeGreaterThan(morningBaseLayer);

    for (const tag of ["button", "input", "select", "textarea", "table", "dialog"]) {
      const bare = document.createElement(tag);
      const matchedMorningKit = kitCascade.rules.filter(
        (r) => r.layer === morningKitLayer && selectorMatchesElement(bare, r.selector),
      );
      expect(matchedMorningKit, `bare <${tag}> must match 0 @layer morning-kit rules`).toHaveLength(0);
      const matchedPrimer = kitCascade.rules.filter(
        (r) => r.layer === morningBaseLayer && selectorMatchesElement(bare, r.selector),
      );
      if (tag !== "dialog") {
        expect(matchedPrimer.length, `bare <${tag}> must match @layer morning-base primer rules`).toBeGreaterThan(0);
      }
      for (const rule of matchedPrimer) {
        expect(specificityOf(rule.selector), `primer rule ${rule.selector} must have zero specificity`).toEqual([0, 0, 0]);
      }
    }

    const bareBtn = document.createElement("button");
    expect(resolveCascaded(kitCascade.rules, bareBtn, "border-radius")).toContain("var(--morning-radius-control");
    const authorOverrideBareBtn = parseCascade(`${LAYER_ORDER}\n${kitCSS}\nbutton { background-color: rgb(9, 8, 7); }`).rules;
    expect(resolveCascaded(authorOverrideBareBtn, bareBtn, "background-color")).toBe("rgb(9, 8, 7)");
  });

  it("parses .mk-switch::before cleanly at minimum legal specificity (0,0,1) and lets components, utilities, and unlayered CSS override it", () => {
    const kitOnly = parseCascade(`${LAYER_ORDER}\n${kitCSS}`);
    const switchBeforeRules = kitOnly.rules.filter((r) => r.selector.includes(".mk-switch") && r.selector.endsWith("::before"));
    expect(switchBeforeRules).toHaveLength(2);
    for (const rule of switchBeforeRules) {
      expect(specificityOf(rule.selector)).toEqual([0, 0, 1]);
      expect(splitPseudoElement(rule.selector).base).not.toContain("::");
    }

    const switchEl = document.createElement("button");
    switchEl.setAttribute("role", "switch");
    switchEl.setAttribute("aria-checked", "true");
    switchEl.className = "mk-switch my-switch";

    expect(resolveCascaded(kitOnly.rules, switchEl, "transform", "::before")).toBe("translateX(14px)");
    expect(resolveCascaded(kitOnly.rules, switchEl, "background-color", "::before")).toContain("var(--morning-primary-foreground");

    const componentsOverride = parseCascade([
      LAYER_ORDER,
      kitCSS,
      "@layer components { .my-switch::before { background-color: rgb(10, 20, 30); transform: translateX(18px); } }",
    ].join("\n"));
    expect(resolveCascaded(componentsOverride.rules, switchEl, "background-color", "::before")).toBe("rgb(10, 20, 30)");
    expect(resolveCascaded(componentsOverride.rules, switchEl, "transform", "::before")).toBe("translateX(18px)");

    const utilitiesOverride = parseCascade([
      LAYER_ORDER,
      kitCSS,
      "@layer components { .my-switch::before { background-color: rgb(10, 20, 30); } }",
      "@layer utilities { .my-switch::before { background-color: rgb(40, 50, 60); } }",
    ].join("\n"));
    expect(resolveCascaded(utilitiesOverride.rules, switchEl, "background-color", "::before")).toBe("rgb(40, 50, 60)");

    const unlayeredOverride = parseCascade([
      LAYER_ORDER,
      kitCSS,
      "@layer utilities { .my-switch::before { background-color: rgb(40, 50, 60); } }",
      ".my-switch::before { background-color: rgb(70, 80, 90); }",
    ].join("\n"));
    expect(resolveCascaded(unlayeredOverride.rules, switchEl, "background-color", "::before")).toBe("rgb(70, 80, 90)");
  });
});
