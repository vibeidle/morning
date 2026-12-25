import { defineAttrProps, putAttr } from "../core/dom";
import { MkElement } from "../core/element";
import { lazySheet } from "../core/tokens";
import { KIT_ICONS, resolveKitIcon } from "../icons/icons";

const SVG_NS = "http://www.w3.org/2000/svg";
const SVG_PATH_RE = /^[MmLlHhVvCcSsQqTtAaZz0-9.,+\-\s]+$/;
const SVG_VIEWBOX_RE = /^-?\d+(?:\.\d+)?\s+-?\d+(?:\.\d+)?\s+\d+(?:\.\d+)?\s+\d+(?:\.\d+)?$/;
const MAX_SVG_PATH_LENGTH = 2048;

const getIconStyleSheet = lazySheet(
  `:host{display:inline-flex;align-items:center;justify-content:center;vertical-align:middle;line-height:0;flex-shrink:0}:host([hidden]){display:none}svg{display:block;flex-shrink:0}`,
);

function setAttrs(el: Element, attrs: Readonly<Record<string, string | null>>): void {
  for (const [k, v] of Object.entries(attrs)) putAttr(el, k, v);
}

function createSvgNode(spec: string, rawPath = false): SVGElement {
  if (!rawPath && spec[1] === " ") {
    const p = spec.split(" ");
    const tag = p[0] === "r" ? "rect" : p[0] === "e" ? "ellipse" : "circle";
    const el = document.createElementNS(SVG_NS, tag);
    if (tag === "rect") {
      setAttrs(el, { x: p[1], y: p[2], width: p[3], height: p[4], rx: p[5] && p[5] !== "0" ? p[5] : null, ry: p[6] || null });
    } else if (tag === "ellipse") {
      setAttrs(el, { cx: p[1], cy: p[2], rx: p[3], ry: p[4] });
    } else {
      setAttrs(el, { cx: p[1], cy: p[2], r: p[3], fill: p[0] === "f" ? "currentColor" : null });
    }
    return el;
  }
  const path = document.createElementNS(SVG_NS, "path");
  putAttr(path, "d", spec);
  return path;
}

function configureSvg(svg: SVGSVGElement, size: number, viewBox: string, fillMode: boolean, strokeWidth: number): void {
  const s = String(size);
  setAttrs(
    svg,
    fillMode
      ? { width: s, height: s, viewBox, fill: "currentColor", stroke: "none", "stroke-width": null, "stroke-linecap": null, "stroke-linejoin": null }
      : { width: s, height: s, viewBox, fill: "none", stroke: "currentColor", "stroke-width": String(strokeWidth), "stroke-linecap": "round", "stroke-linejoin": "round" },
  );
}

/** Builds an inline decorative SVG element from the allowlisted KIT_ICONS table. */
export function createKitIconSvg(name: keyof typeof KIT_ICONS, size: number, strokeWidth = 1.75): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, "svg");
  configureSvg(svg, size, "0 0 24 24", false, strokeWidth);
  putAttr(svg, "aria-hidden", "true");
  svg.append(...(KIT_ICONS[name] ?? KIT_ICONS.puzzle).split("|").map((part) => createSvgNode(part)));
  return svg;
}

interface ResolvedSvgSpec {
  nodes: readonly string[];
  viewBox: string;
  fillMode: boolean;
  rawPath: boolean;
}

const builtInSpec = (nodes: readonly string[]): ResolvedSvgSpec => ({ nodes, viewBox: "0 0 24 24", fillMode: false, rawPath: false });
const fallbackPuzzleSpec = (): ResolvedSvgSpec => builtInSpec(KIT_ICONS.puzzle.split("|"));

function resolveIconSpec(icon: MorningPluginIcon | undefined, nameAttr: string): ResolvedSvgSpec {
  if (icon !== undefined && icon !== "") {
    if (typeof icon === "string") {
      const found = resolveKitIcon(icon.trim());
      return found ? builtInSpec(found) : fallbackPuzzleSpec();
    }
    if (typeof icon === "object" && icon !== null) {
      if (typeof icon.name === "string" && icon.name.trim()) {
        const found = resolveKitIcon(icon.name.trim());
        return found ? builtInSpec(found) : fallbackPuzzleSpec();
      }
      const modeValid = icon.mode === undefined || icon.mode === "stroke" || icon.mode === "fill";
      if (
        modeValid &&
        typeof icon.path === "string" &&
        icon.path.trim().length > 0 &&
        icon.path.length <= MAX_SVG_PATH_LENGTH &&
        SVG_PATH_RE.test(icon.path)
      ) {
        const viewBox = typeof icon.viewBox === "string" && SVG_VIEWBOX_RE.test(icon.viewBox) ? icon.viewBox : "0 0 24 24";
        return { nodes: [icon.path], viewBox, fillMode: icon.mode === "fill", rawPath: true };
      }
    }
    return fallbackPuzzleSpec();
  }
  const found = nameAttr.trim() ? resolveKitIcon(nameAttr.trim()) : undefined;
  return found ? builtInSpec(found) : fallbackPuzzleSpec();
}

/** Autonomous Shadow DOM icon element rendering allowlisted Lucide geometry or sanitized single-<path> SVGs. */
export class MkIconElementImpl extends MkElement implements MkIconElement {
  static readonly observedAttributes = ["name", "size", "stroke-width", "label"] as const;

  declare name: string;
  declare size: number;
  declare strokeWidth: number;
  declare label: string;

  readonly #svg: SVGSVGElement;
  #icon: MorningPluginIcon | undefined;

  constructor() {
    super();
    const root = this.attachKitShadow([getIconStyleSheet()]);
    this.#svg = document.createElementNS(SVG_NS, "svg");
    setAttrs(this.#svg, { part: "svg", focusable: "false" });
    root.append(this.#svg);
  }

  connectedCallback(): void {
    this.#render();
  }

  attributeChangedCallback(_name: string, oldValue: string | null, newValue: string | null): void {
    if (oldValue !== newValue) this.#render();
  }

  get icon(): MorningPluginIcon | undefined { return this.#icon; }
  set icon(value: MorningPluginIcon | undefined) {
    this.#icon = value;
    this.#render();
  }

  #render(): void {
    const spec = resolveIconSpec(this.#icon, this.name);
    configureSvg(this.#svg, this.size, spec.viewBox, spec.fillMode, this.strokeWidth);
    const label = this.label.trim();
    setAttrs(
      this.#svg,
      label
        ? { role: "img", "aria-label": label, "aria-hidden": null }
        : { "aria-hidden": "true", role: null, "aria-label": null },
    );
    this.#svg.replaceChildren(...spec.nodes.map((node) => createSvgNode(node, spec.rawPath)));
  }
}

defineAttrProps(MkIconElementImpl.prototype, [
  ["name", "s", "name"],
  ["size", "n", "size", 16],
  ["strokeWidth", "n", "stroke-width", 1.75],
  ["label", "s", "label"],
]);
