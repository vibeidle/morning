// @vitest-environment jsdom
import { render, screen } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { compile } from "tailwindcss";
import { beforeAll, describe, expect, it } from "vitest";
import { Button } from "./button";
import { Input, NativeSelect } from "./form";

/**
 * These checks keep Web controls at the geometry the UI design standard sets:
 * 32 px default and 28 px small Web controls, with the 6 px control radius
 * that Web shares with native. jsdom has no layout, so the rendered classes go
 * through Tailwind's compiler with app.css, and each element's final height and
 * radius come from cascading the compiled rules that match it. The plain
 * input and selects have the shapes of the table search and table settings
 * controls, which do not use Input or NativeSelect.
 */
const web = join(dirname(fileURLToPath(import.meta.url)), "../../..");
const sheet = readFileSync(join(web, "src/app.css"), "utf8");
const packages: Record<string, string> = { tailwindcss: "tailwindcss/index.css", "tw-animate-css": "tw-animate-css/dist/tw-animate.css" };

/** Rule is one style rule's own declarations, with where it sits in the cascade. */
type Rule = { selector: string; layer: number; order: number; declarations: [string, string][] };

let rules: Rule[] = [];
let vars = new Map<string, string>();

/** compileFor builds app.css with the utilities for the given classes. */
async function compileFor(classes: string[]) {
  const compiler = await compile(sheet, {
    base: join(web, "src"),
    loadStylesheet: async (id: string) => {
      const path = join(web, "node_modules", packages[id] ?? id);
      return { path, base: dirname(path), content: readFileSync(path, "utf8") };
    },
  });
  return compiler.build(classes);
}

/**
 * parse reads style rules from the compiled sheet. Rules inside @layer blocks
 * keep their layer's rank; unlayered rules rank above every layer. Rules under
 * @media, @supports and other conditions, and rules nested in a style rule
 * (state variants such as &:hover), do not apply to a resting control.
 */
function parse(css: string) {
  const text = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const layers: string[] = [];
  const out: Rule[] = [];
  let order = 0;
  function block(from: number, layer: number, applies: boolean): number {
    let i = from;
    let start = from;
    while (i < text.length) {
      const ch = text[i];
      if (ch === "}") return i + 1;
      if (ch === ";") {
        const statement = text.slice(start, i).trim();
        const names = /^@layer\s+([^{]+)$/.exec(statement);
        if (names) for (const name of names[1].split(",").map((n) => n.trim())) if (!layers.includes(name)) layers.push(name);
        start = ++i;
        continue;
      }
      if (ch !== "{") {
        i++;
        continue;
      }
      const prelude = text.slice(start, i).trim();
      const layer_ = /^@layer\s+([\w-]+)$/.exec(prelude);
      if (layer_) {
        if (!layers.includes(layer_[1])) layers.push(layer_[1]);
        i = block(i + 1, layers.indexOf(layer_[1]), applies);
      } else if (prelude.startsWith("@")) {
        i = block(i + 1, layer, false);
      } else {
        i = rule(prelude, i + 1, layer, applies);
      }
      start = i;
    }
    return i;
  }
  function rule(selector: string, from: number, layer: number, applies: boolean): number {
    const declarations: [string, string][] = [];
    let i = from;
    let start = from;
    while (i < text.length) {
      const ch = text[i];
      if (ch === ";" || ch === "}") {
        const d = /^\s*([-\w]+)\s*:\s*([\s\S]+?)\s*$/.exec(text.slice(start, i));
        if (d) declarations.push([d[1], d[2]]);
        if (ch === "}") break;
        start = ++i;
      } else if (ch === "{") {
        for (let depth = 0; i < text.length; i++) {
          if (text[i] === "{") depth++;
          else if (text[i] === "}" && --depth === 0) break;
        }
        start = ++i;
      } else i++;
    }
    if (applies) out.push({ selector, layer, order: order++, declarations });
    return i + 1;
  }
  block(0, Number.MAX_SAFE_INTEGER, true);
  return out.map((r) => ({ ...r, layer: r.layer === Number.MAX_SAFE_INTEGER ? layers.length : r.layer }));
}

/** specificity scores one simple selector; :where() counts nothing, :is() and :not() count their argument. */
function specificity(selector: string): number {
  let s = selector;
  while (/:where\(/.test(s)) s = s.replace(/:where\((?:[^()]|\([^()]*\))*\)/g, "");
  s = s.replace(/:(?:is|not)\(((?:[^()]|\([^()]*\))*)\)/g, " $1");
  const ids = (s.match(/#[\w-]+/g) ?? []).length;
  const classes = (s.match(/\.[\w\\:[\]/.-]+|\[[^\]]+\]|:(?!:)[\w-]+/g) ?? []).length;
  const types = (s.replace(/\[[^\]]+\]|\.[\w\\:[\]/.-]+/g, "").match(/(^|[\s>+~(,])[a-z][\w-]*/gi) ?? []).length;
  return ids * 1e6 + classes * 1e3 + types;
}

/**
 * matching splits each rule's selector list and keeps the parts the element
 * matches. Pseudo-element and vendor selectors throw in jsdom and never match.
 */
function matching(element: Element) {
  return rules.flatMap((rule) =>
    splitList(rule.selector).flatMap((selector) => {
      try {
        return element.matches(selector) ? [{ rule, score: specificity(selector) }] : [];
      } catch {
        return [];
      }
    }),
  );
}

/** splitList splits a selector list at top-level commas. */
function splitList(selector: string) {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < selector.length; i++) {
    if (selector[i] === "(") depth++;
    else if (selector[i] === ")") depth--;
    else if (selector[i] === "," && depth === 0) {
      parts.push(selector.slice(start, i).trim());
      start = i + 1;
    }
  }
  return [...parts, selector.slice(start).trim()];
}

/** cascaded is the winning value of a property on the element, or undefined. */
function cascaded(element: Element, property: string) {
  let best: { value: string; key: [number, number, number] } | undefined;
  for (const { rule, score } of matching(element)) {
    for (const [name, value] of rule.declarations) {
      if (name !== property) continue;
      const key: [number, number, number] = [rule.layer, score, rule.order];
      if (!best || key[0] > best.key[0] || (key[0] === best.key[0] && (key[1] > best.key[1] || (key[1] === best.key[1] && key[2] >= best.key[2]))))
        best = { value, key };
    }
  }
  return best?.value;
}

/** px resolves var() and calc() over rem, px and infinity into pixels. */
function px(value: string): number {
  let v = value;
  for (let i = 0; i < 10 && v.includes("var("); i++) v = v.replace(/var\((--[\w-]+)(?:,\s*([^()]+))?\)/g, (_, name: string, fallback?: string) => vars.get(name) ?? fallback ?? "NaN");
  const numeric = v
    .replace(/calc/g, "")
    .replace(/infinity/g, "1e999")
    .replace(/(-?[\d.]+(?:e\d+)?)rem/g, (_, n: string) => String(Number(n) * 16))
    .replace(/(-?[\d.]+(?:e\d+)?)px/g, "$1");
  if (!/^[\de.+\-*/() ]+$/.test(numeric)) throw new Error(`cannot resolve ${value} -> ${numeric}`);
  return Function(`return (${numeric})`)() as number;
}

/**
 * geometry is the element's final border-box height (height clamped by
 * min-height and max-height) and its used corner radius, which CSS limits to
 * half the height for these controls, all at least as wide as they are tall.
 */
function geometry(element: Element) {
  const height = cascaded(element, "height");
  const radius = cascaded(element, "border-radius");
  if (height === undefined || radius === undefined) throw new Error(`${element.outerHTML} has height ${height} and radius ${radius}`);
  const min = cascaded(element, "min-height");
  const max = cascaded(element, "max-height");
  const h = Math.max(min && min !== "auto" ? px(min) : 0, Math.min(px(height), max && max !== "none" ? px(max) : Infinity));
  return { height: h, radius: Math.min(px(radius), h / 2) };
}

describe("control geometry", () => {
  beforeAll(async () => {
    render(
      <>
        <Button>保存</Button>
        <Button size="sm">取消</Button>
        <Button size="icon" aria-label="更多" />
        <Button variant="outline" size="icon-sm" className="rounded-full" aria-label="回到最新消息" />
        <Input aria-label="名称" />
        <NativeSelect aria-label="状态" />
        <input aria-label="搜索此表" />
        <select aria-label="主字段" />
        <input type="number" className="w-24" aria-label="宽度" />
        <input type="checkbox" aria-label="可见" />
      </>,
    );
    const classes = [...document.querySelectorAll("button, input, select")].flatMap((e) => [...e.classList]);
    const css = await compileFor(classes);
    rules = parse(css);
    vars = new Map(rules.filter((r) => r.selector.includes(":root")).flatMap((r) => r.declarations.filter(([name]) => name.startsWith("--"))));
  });

  it("draws default buttons 32 px tall with the 6 px control radius", () => {
    expect(geometry(screen.getByRole("button", { name: "保存" }))).toEqual({ height: 32, radius: 6 });
    expect(geometry(screen.getByRole("button", { name: "更多" }))).toEqual({ height: 32, radius: 6 });
  });

  it("draws small buttons 28 px tall", () => {
    expect(geometry(screen.getByRole("button", { name: "取消" }))).toEqual({ height: 28, radius: 6 });
  });

  it("matches inputs and selects to the default button", () => {
    expect(geometry(screen.getByRole("textbox", { name: "名称" }))).toEqual({ height: 32, radius: 6 });
    expect(geometry(screen.getByRole("combobox", { name: "状态" }))).toEqual({ height: 32, radius: 6 });
  });

  it("gives plain text inputs and selects the control geometry", () => {
    expect(geometry(screen.getByRole("textbox", { name: "搜索此表" }))).toEqual({ height: 32, radius: 6 });
    expect(geometry(screen.getByRole("combobox", { name: "主字段" }))).toEqual({ height: 32, radius: 6 });
    expect(geometry(screen.getByRole("spinbutton", { name: "宽度" }))).toEqual({ height: 32, radius: 6 });
    expect(cascaded(screen.getByRole("checkbox", { name: "可见" }), "height")).toBeUndefined();
  });

  it("leaves the width, border and fill of plain controls as they were", () => {
    for (const element of [screen.getByRole("textbox", { name: "搜索此表" }), screen.getByRole("combobox", { name: "主字段" })]) {
      const added = ["padding", "padding-inline", "padding-left", "padding-right", "border", "border-width", "border-color", "background-color"].map((p) => [p, cascaded(element, p)]);
      expect(Object.fromEntries(added), element.outerHTML).toEqual({
        padding: "0",
        border: "0 solid",
        "padding-inline": undefined,
        "padding-left": undefined,
        "padding-right": undefined,
        "border-width": undefined,
        "border-color": "var(--border)",
        "background-color": "transparent",
      });
    }
  });

  it("lets a caller's radius replace the control radius", () => {
    expect(geometry(screen.getByRole("button", { name: "回到最新消息" }))).toEqual({ height: 28, radius: 14 });
  });
});
