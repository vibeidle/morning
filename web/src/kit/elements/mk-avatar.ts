import avatarCSS from "../styles/shadow-avatar.css?raw";
import { defineAttrProps, emit, getAttr, h, observeOnceVisible, on, putAttr, setStrAttr } from "../core/dom";
import { MkElement } from "../core/element";
import { getTokenStyleSheet, lazySheet } from "../core/tokens";
import { resolveMediaSource } from "../core/url";

const getAvatarStyleSheet = lazySheet(avatarCSS);
const normalizeShape = (raw: string | null): MkAvatarShape => (raw === "rounded" ? "rounded" : "circle");

/** Computes a CJK-aware avatar monogram matching Morning host conventions, stripping bracketed prefixes. */
export function avatarInitials(name?: string): string {
  let text = (name ?? "").trim();
  const tag = /^[【\[(（]([^】\])）]+)[】\])）]\s*/u.exec(text);
  if (tag) {
    const remainder = text.slice(tag[0].length).replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, "");
    if (/\p{Script=Han}/u.test(remainder)) text = remainder;
    else return [...tag[1].replace(/[^\p{L}\p{N}]/gu, "")].slice(0, 2).join("").toUpperCase() || "?";
  }
  text = text.replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, "");
  if (!text) return "?";
  const first = [...text][0];
  if (/\p{Script=Han}/u.test(first)) return first;
  const words = text.split(/\s+/).filter(Boolean);
  return (words.length > 1 ? words[0][0] + words[1][0] : text.slice(0, 2)).toUpperCase();
}

/** Derives a deterministic hue in [0, 360) from a seed or display name. */
export function avatarHueOf(seed?: string): number {
  let hVal = 0;
  for (const ch of seed ?? "") hVal = (hVal * 31 + ch.charCodeAt(0)) % 360;
  return hVal;
}

/** Autonomous Shadow DOM avatar with 200px lazy loading, L-008 URL validation, and deterministic CJK initials. */
export class MkAvatarElementImpl extends MkElement implements MkAvatarElement {
  static readonly observedAttributes = ["src", "name", "seed", "size", "shape", "aria-label"] as const;

  declare name: string;
  declare seed: string;
  declare size: number;

  readonly #root: HTMLSpanElement;
  readonly #initials: HTMLSpanElement;
  #img: HTMLImageElement | null = null;
  #visible = typeof IntersectionObserver !== "function";
  #failedSrc: string | undefined;
  #activeRenderedSrc = "";
  #unobserveVisibility: (() => void) | undefined;
  #managedAriaHidden = false;

  constructor() {
    super();
    const shadow = this.attachKitShadow([getTokenStyleSheet(), getAvatarStyleSheet()]);
    this.#initials = h("span", { class: "initials", part: "initials" });
    this.#root = h("span", { class: "root", part: "root" }, this.#initials);
    shadow.append(h("span", { class: "wrap" }, this.#root, h("span", { class: "badge" }, h("slot", { name: "badge" }))));
  }

  connectedCallback(): void {
    if (!this.#visible) {
      this.#unobserveVisibility?.();
      this.#unobserveVisibility = observeOnceVisible("200px", this, () => {
        this.#visible = true;
        if (this.isConnected) this.#render();
      });
    }
    this.#render();
  }

  override disconnectedCallback(): void {
    this.#unobserveVisibility?.();
    this.#unobserveVisibility = undefined;
    super.disconnectedCallback();
  }

  attributeChangedCallback(name: string, oldValue: string | null, newValue: string | null): void {
    if (oldValue === newValue) return;
    if (name === "src") this.#failedSrc = undefined;
    if (this.isConnected) this.#render();
  }

  get src(): string { return getAttr(this, "src") ?? ""; }
  set src(v: string) {
    const next = typeof v === "string" ? v : "";
    if (next !== this.src) this.#failedSrc = undefined;
    setStrAttr(this, "src", next);
  }

  get shape(): MkAvatarShape { return normalizeShape(getAttr(this, "shape")); }
  set shape(v: MkAvatarShape) { setStrAttr(this, "shape", normalizeShape(v)); }

  #syncA11y(): void {
    const ariaLabel = getAttr(this, "aria-label")?.trim();
    if (ariaLabel) {
      if (this.#managedAriaHidden) {
        putAttr(this, "aria-hidden", null);
        this.#managedAriaHidden = false;
      }
      putAttr(this.#root, "aria-hidden", null);
      putAttr(this.#root, "role", "img");
      putAttr(this.#root, "aria-label", ariaLabel);
      return;
    }
    if (!this.hasAttribute("aria-hidden")) {
      putAttr(this, "aria-hidden", "true");
      this.#managedAriaHidden = true;
    }
    putAttr(this.#root, "aria-hidden", "true");
    putAttr(this.#root, "role", null);
    putAttr(this.#root, "aria-label", null);
  }

  #removeImage(): void {
    this.#img?.remove();
    this.#img = null;
    this.#activeRenderedSrc = "";
  }

  #render(): void {
    this.#syncA11y();
    const size = this.size;
    this.#root.className = this.shape === "rounded" ? "root rounded" : "root";
    const s = this.#root.style;
    s.width = s.height = `${size}px`;
    s.fontSize = `${Math.max(10, Math.round(size * 0.38))}px`;
    s.setProperty("--_h", String(avatarHueOf(this.seed || this.name)));
    this.#initials.textContent = avatarInitials(this.name);

    const rawSrc = this.src;
    const resolved = rawSrc && this.#visible && this.#failedSrc !== rawSrc ? resolveMediaSource(rawSrc) : undefined;
    if (!resolved) {
      this.#removeImage();
      return;
    }
    if (this.#img && this.#activeRenderedSrc === resolved.url) return;

    this.#removeImage();
    const img = h("img", { class: "image", part: "image", alt: "", loading: "lazy", referrerpolicy: "no-referrer" });
    img.src = resolved.url;
    on(img, "error", () => {
      if (this.src !== rawSrc) return;
      this.#failedSrc = rawSrc;
      this.#removeImage();
      emit<MkAvatarErrorDetail>(this, "mk-error", { src: rawSrc });
    });
    this.#img = img;
    this.#activeRenderedSrc = resolved.url;
    this.#root.append(img);
  }
}

defineAttrProps(MkAvatarElementImpl.prototype, [
  ["name", "s", "name"],
  ["seed", "s", "seed"],
  ["size", "n", "size", 32],
]);
