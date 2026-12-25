import lightboxElCSS from "../styles/shadow-lightbox-el.css?raw";
import { defineAttrProps, emit, getAttr, getMorningBridge, h, on, putAttr, setBoolAttr, setStrAttr } from "../core/dom";
import { MkElement } from "../core/element";
import { nextOverlayZIndex, registerCloseLayer } from "../core/escape";
import { kitLabels } from "../core/labels";
import { getTokenStyleSheet, lazySheet } from "../core/tokens";
import { restoreReturnTarget, snapshotReturnTarget } from "../core/trigger";
import { resolveMediaSource } from "../core/url";
import { createKitIconSvg } from "./mk-icon";

const getLightboxElStyleSheet = lazySheet(lightboxElCSS);
const MIN_ZOOM = 0.5;
const MAX_ZOOM = 4;
const ZOOM_STEP = 0.25;

/** Autonomous Shadow DOM image/video lightbox with gallery navigation, zoom controls, download hook, and LIFO Escape stack. */
export class MkLightboxElementImpl extends MkElement implements MkLightboxElement {
  static readonly observedAttributes = ["open", "src", "kind", "alt", "poster", "index"] as const;

  declare src: string;
  declare alt: string;
  declare poster: string;

  readonly #backdrop: HTMLDivElement;
  readonly #stage: HTMLDivElement;
  readonly #counter: HTMLSpanElement;
  readonly #zoomLabel: HTMLButtonElement;
  readonly #zoomOutBtn: HTMLButtonElement;
  readonly #zoomInBtn: HTMLButtonElement;
  readonly #downloadBtn: HTMLButtonElement;
  readonly #closeBtn: HTMLButtonElement;
  readonly #prevBtn: HTMLButtonElement;
  readonly #nextBtn: HTMLButtonElement;

  #isOpen = false;
  #items: readonly MkLightboxItem[] | undefined;
  #index = 0;
  #zoom = 1;
  #unsubLayer: (() => void) | undefined;
  #unsubKey: (() => void) | undefined;
  #returnTarget: HTMLElement | null = null;

  constructor() {
    super();
    const shadow = this.attachKitShadow([getTokenStyleSheet(), getLightboxElStyleSheet()]);
    this.#backdrop = h("div", { class: "bk", part: "backdrop" });
    this.#counter = h("span", { class: "ct", part: "counter", hidden: "" });
    this.#zoomOutBtn = h("button", { type: "button", class: "ib", part: "zoom-out-btn", "aria-label": "Zoom out" }, createKitIconSvg("zoom-out", 15, 2));
    this.#zoomLabel = h("button", { type: "button", class: "ct", part: "zoom-reset-btn", "aria-label": "Reset zoom" }, "100%");
    this.#zoomInBtn = h("button", { type: "button", class: "ib", part: "zoom-in-btn", "aria-label": "Zoom in" }, createKitIconSvg("zoom-in", 15, 2));
    this.#downloadBtn = h("button", { type: "button", class: "ib", part: "download-btn", "aria-label": "Download" }, createKitIconSvg("download", 15, 2));
    this.#closeBtn = h("button", { type: "button", class: "ib", part: "close-btn" }, createKitIconSvg("x", 15, 2));
    const toolbar = h(
      "div",
      { class: "tb", part: "toolbar" },
      h("div", { class: "tg" }, this.#counter),
      h("div", { class: "tg" }, this.#zoomOutBtn, this.#zoomLabel, this.#zoomInBtn, this.#downloadBtn, this.#closeBtn),
    );
    this.#stage = h("div", { class: "st", part: "stage", role: "dialog", "aria-modal": "true" });
    this.#prevBtn = h("button", { type: "button", class: "ib nv pr", part: "prev-btn", "aria-label": "Previous", hidden: "" }, createKitIconSvg("chevron-left", 18, 2));
    this.#nextBtn = h("button", { type: "button", class: "ib nv nx", part: "next-btn", "aria-label": "Next", hidden: "" }, createKitIconSvg("chevron-right", 18, 2));
    shadow.append(this.#backdrop, toolbar, this.#stage, this.#prevBtn, this.#nextBtn);

    on(this.#backdrop, "click", () => this.#setOpen(false, "backdrop"));
    on(this.#stage, "click", (e) => {
      if (e.target === this.#stage) this.#setOpen(false, "backdrop");
    });
    on(this.#closeBtn, "click", () => this.#setOpen(false, "close-button"));
    on(this.#prevBtn, "click", () => this.prev());
    on(this.#nextBtn, "click", () => this.next());
    on(this.#zoomInBtn, "click", () => this.zoomIn());
    on(this.#zoomOutBtn, "click", () => this.zoomOut());
    on(this.#zoomLabel, "click", () => this.resetZoom());
    on(this.#downloadBtn, "click", () => this.#handleDownload());
  }

  connectedCallback(): void {
    this.track(() => {
      this.#teardownOpenState();
    });
    if (this.hasAttribute("open") && getAttr(this, "open")?.trim().toLowerCase() !== "false") {
      this.#setOpen(true, "api", false);
    }
  }

  attributeChangedCallback(name: string, oldVal: string | null, newVal: string | null): void {
    if (oldVal === newVal) return;
    if (name === "open") {
      const want = newVal !== null && newVal.trim().toLowerCase() !== "false";
      if (this.isConnected && want !== this.#isOpen) {
        this.#setOpen(want, "api");
      }
      return;
    }
    if (name === "index") {
      const parsed = Number.parseInt(newVal ?? "0", 10);
      this.#index = Number.isFinite(parsed) && parsed >= 0 ? parsed : 0;
    }
    if (this.#isOpen) this.#renderStage();
  }

  get open(): boolean {
    return this.#isOpen || (this.hasAttribute("open") && getAttr(this, "open")?.trim().toLowerCase() !== "false");
  }
  set open(v: boolean) {
    const next = Boolean(v);
    if (this.isConnected) {
      this.#setOpen(next, "api");
    } else {
      setBoolAttr(this, "open", next, false);
    }
  }

  get kind(): "image" | "video" {
    return getAttr(this, "kind") === "video" ? "video" : "image";
  }
  set kind(v: "image" | "video") {
    setStrAttr(this, "kind", v === "video" ? "video" : "image");
  }

  get items(): readonly MkLightboxItem[] | undefined {
    return this.#items;
  }
  set items(v: readonly MkLightboxItem[] | undefined) {
    this.#items = Array.isArray(v) ? [...v] : undefined;
    this.#clampIndex();
    if (this.#isOpen) this.#renderStage();
  }

  get index(): number {
    return this.#index;
  }
  set index(v: number) {
    const next = Number.isFinite(v) ? Math.max(0, Math.floor(v)) : 0;
    this.#index = next;
    this.#clampIndex();
    putAttr(this, "index", String(this.#index));
    if (this.#isOpen) this.#renderStage();
  }

  get zoom(): number {
    return this.#zoom;
  }

  /** Opens the lightbox, optionally jumping to a specific gallery index. */
  show(index?: number): void {
    if (typeof index === "number" && Number.isFinite(index)) {
      this.#index = Math.max(0, Math.floor(index));
      this.#clampIndex();
      putAttr(this, "index", String(this.#index));
    }
    this.#setOpen(true, "api");
  }

  /** Closes the lightbox, pauses video playback, and restores focus. */
  close(): void {
    this.#setOpen(false, "api");
  }

  /** Advances to the next gallery item when multiple items are present. */
  next(): void {
    const list = this.#resolvedItems();
    if (list.length <= 1) return;
    this.#switchIndex((this.#index + 1) % list.length);
  }

  /** Moves to the previous gallery item when multiple items are present. */
  prev(): void {
    const list = this.#resolvedItems();
    if (list.length <= 1) return;
    this.#switchIndex((this.#index - 1 + list.length) % list.length);
  }

  /** Increases image zoom level up to 4x. */
  zoomIn(): void {
    this.#setZoom(this.#zoom + ZOOM_STEP);
  }

  /** Decreases image zoom level down to 0.5x. */
  zoomOut(): void {
    this.#setZoom(this.#zoom - ZOOM_STEP);
  }

  /** Resets image zoom back to 100%. */
  resetZoom(): void {
    this.#setZoom(1);
  }

  /** Pauses any playing video inside the lightbox stage. */
  pause(): void {
    const videos = this.#stage.querySelectorAll("video,audio");
    for (const el of videos) {
      const media = el as HTMLMediaElement;
      if (typeof media.pause === "function" && !media.paused) {
        try {
          media.pause();
        } catch {}
      }
    }
  }

  #resolvedItems(): MkLightboxItem[] {
    if (this.#items && this.#items.length > 0) return [...this.#items];
    if (this.src) {
      return [{ src: this.src, kind: this.kind, alt: this.alt || undefined, poster: this.poster || undefined }];
    }
    return [];
  }

  #clampIndex(): void {
    const len = this.#resolvedItems().length;
    if (len === 0) {
      this.#index = 0;
    } else if (this.#index >= len) {
      this.#index = len - 1;
    } else if (this.#index < 0) {
      this.#index = 0;
    }
  }

  #switchIndex(nextIdx: number): void {
    this.pause();
    this.#index = nextIdx;
    this.#zoom = 1;
    putAttr(this, "index", String(nextIdx));
    const list = this.#resolvedItems();
    const item = list[nextIdx];
    this.#renderStage();
    if (item) {
      emit<MkLightboxIndexChangeDetail>(this, "mk-index-change", { index: nextIdx, item });
    }
  }

  #setZoom(next: number): void {
    const clamped = Math.round(Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, next)) * 100) / 100;
    this.#zoom = clamped;
    this.#zoomLabel.textContent = `${Math.round(clamped * 100)}%`;
    this.#zoomOutBtn.disabled = clamped <= MIN_ZOOM;
    this.#zoomInBtn.disabled = clamped >= MAX_ZOOM;
    const img = this.#stage.querySelector("img");
    if (img) img.style.transform = clamped === 1 ? "" : `scale(${clamped})`;
  }

  #teardownOpenState(): void {
    this.pause();
    this.#unsubLayer?.();
    this.#unsubLayer = undefined;
    this.#unsubKey?.();
    this.#unsubKey = undefined;
    this.#stage.replaceChildren();
    this.#isOpen = false;
  }

  #setOpen(next: boolean, reason: MkLightboxCloseReason, shouldEmit = true): void {
    if (next === this.#isOpen) return;
    this.#isOpen = next;
    setBoolAttr(this, "open", next, false);

    if (next) {
      this.#returnTarget = snapshotReturnTarget();
      this.#zoom = 1;
      this.#clampIndex();
      this.style.zIndex = String(nextOverlayZIndex());
      this.#renderStage();
      this.#unsubLayer?.();
      this.#unsubLayer = registerCloseLayer(() => {
        if (!this.#isOpen) return false;
        this.#setOpen(false, "escape");
        return true;
      });
      this.#unsubKey?.();
      this.#unsubKey = on(document, "keydown", ((e: KeyboardEvent) => {
        if (!this.#isOpen || e.defaultPrevented) return;
        if (e.key === "ArrowLeft") {
          e.preventDefault();
          this.prev();
        } else if (e.key === "ArrowRight") {
          e.preventDefault();
          this.next();
        } else if (e.key === "+" || e.key === "=") {
          e.preventDefault();
          this.zoomIn();
        } else if (e.key === "-") {
          e.preventDefault();
          this.zoomOut();
        } else if (e.key === "0") {
          e.preventDefault();
          this.resetZoom();
        }
      }) as EventListener);
    } else {
      this.#teardownOpenState();
      const target = this.#returnTarget;
      this.#returnTarget = null;
      restoreReturnTarget(target);
    }

    if (shouldEmit) {
      emit<MkLightboxOpenChangeDetail>(this, "mk-open-change", { open: next, reason });
    }
  }

  #handleDownload(): void {
    const list = this.#resolvedItems();
    const item = list[this.#index];
    if (!item) return;
    const ev = emit<MkLightboxDownloadDetail>(this, "mk-download", { item, index: this.#index }, true);
    if (ev.defaultPrevented) return;
    const resolved = resolveMediaSource(item.src);
    if (!resolved) return;
    const filename = item.name || item.alt || (item.kind === "video" ? "video" : "image");
    const bridge = getMorningBridge();
    if (resolved.isMediaRef && bridge?.files?.save) {
      void bridge.files.save({ ref: item.src, name: filename }).catch(() => {});
      return;
    }
    const a = h("a", { href: resolved.url, download: filename, rel: "noopener noreferrer" });
    a.click();
  }

  #renderStage(): void {
    this.pause();
    const list = this.#resolvedItems();
    this.#clampIndex();
    const item = list[this.#index];
    putAttr(this.#closeBtn, "aria-label", kitLabels.close());

    const multi = list.length > 1;
    this.#prevBtn.hidden = !multi;
    this.#nextBtn.hidden = !multi;
    this.#counter.hidden = !multi;
    if (multi) this.#counter.textContent = `${this.#index + 1} / ${list.length}`;

    if (!item) {
      this.#stage.replaceChildren();
      this.#downloadBtn.disabled = true;
      return;
    }
    const resolved = resolveMediaSource(item.src);
    this.#downloadBtn.disabled = !resolved;
    if (!resolved) {
      this.#stage.replaceChildren();
      return;
    }
    const kind = item.kind === "video" ? "video" : "image";
    const label = item.alt?.trim() || item.name?.trim() || (kind === "video" ? kitLabels.video() : kitLabels.image());
    putAttr(this.#stage, "aria-label", label);

    const isImg = kind === "image";
    this.#zoomOutBtn.hidden = !isImg;
    this.#zoomLabel.hidden = !isImg;
    this.#zoomInBtn.hidden = !isImg;

    if (kind === "video") {
      const video = h("video", { "aria-label": label });
      video.src = resolved.url;
      if (item.poster) {
        const p = resolveMediaSource(item.poster);
        if (p) video.poster = p.url;
      }
      video.controls = true;
      video.playsInline = true;
      this.#stage.replaceChildren(video);
    } else {
      const img = h("img", { alt: label, referrerpolicy: "no-referrer" });
      img.src = resolved.url;
      this.#stage.replaceChildren(img);
      this.#setZoom(this.#zoom);
    }
  }
}

defineAttrProps(MkLightboxElementImpl.prototype, [
  ["src", "s", "src"],
  ["alt", "s", "alt"],
  ["poster", "s", "poster"],
]);
