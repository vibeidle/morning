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
  #mountedSig: string | null = null;
  #mountedIndex: number | null = null;
  #stageGen = 0;
  #renderScheduled = false;
  #renderTicket = 0;
  #syncingIndexAttr = false;
  #mediaCleanups: Array<() => void> = [];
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
      this.#setOpen(true, "api", false, false);
    }
  }

  attributeChangedCallback(name: string, oldVal: string | null, newVal: string | null): void {
    if (oldVal === newVal) return;
    if (name === "open") {
      const want = newVal !== null && newVal.trim().toLowerCase() !== "false";
      if (this.isConnected && want !== this.#isOpen) {
        this.#setOpen(want, "api", true, false);
      }
      return;
    }
    if (name === "index") {
      if (this.#syncingIndexAttr) return;
      const parsed = Number.parseInt(newVal ?? "0", 10);
      this.#index = Number.isFinite(parsed) && parsed >= 0 ? parsed : 0;
      if (this.#isOpen) this.#scheduleRender();
      return;
    }
    if (this.#isOpen) this.#scheduleRender();
  }

  get open(): boolean {
    return this.#isOpen || (this.hasAttribute("open") && getAttr(this, "open")?.trim().toLowerCase() !== "false");
  }
  set open(v: boolean) {
    const next = Boolean(v);
    if (this.isConnected) {
      this.#setOpen(next, "api", true, false);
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
    if (this.#isOpen) this.#scheduleRender();
  }

  get index(): number {
    return this.#index;
  }
  set index(v: number) {
    const next = Number.isFinite(v) ? Math.max(0, Math.floor(v)) : 0;
    this.#index = next;
    this.#putIndexAttr(this.#index);
    if (this.#isOpen) this.#scheduleRender();
  }

  get zoom(): number {
    return this.#zoom;
  }

  /** Opens the lightbox, optionally jumping to a specific gallery index. */
  show(index?: number): void {
    if (typeof index === "number" && Number.isFinite(index)) {
      this.#index = Math.max(0, Math.floor(index));
      this.#clampIndex();
      this.#putIndexAttr(this.#index);
    }
    if (this.#isOpen) {
      this.#renderStage();
      return;
    }
    this.#setOpen(true, "api", true, true);
  }

  /** Closes the lightbox, pauses video playback, and restores focus. */
  close(): void {
    this.#setOpen(false, "api");
  }

  /** Advances to the next gallery item when multiple items are present. */
  next(): void {
    const list = this.#resolvedItems();
    if (list.length <= 1) return;
    this.#clampIndex();
    this.#switchIndex((this.#index + 1) % list.length);
  }

  /** Moves to the previous gallery item when multiple items are present. */
  prev(): void {
    const list = this.#resolvedItems();
    if (list.length <= 1) return;
    this.#clampIndex();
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

  #putIndexAttr(val: number): void {
    this.#syncingIndexAttr = true;
    try {
      putAttr(this, "index", String(val));
    } finally {
      this.#syncingIndexAttr = false;
    }
  }

  #clampIndex(): void {
    if (this.#index < 0) {
      this.#index = 0;
    }
    const len = this.#resolvedItems().length;
    if (len > 0 && this.#index >= len) {
      this.#index = len - 1;
    }
  }

  #cancelScheduledRender(): void {
    this.#renderScheduled = false;
    this.#renderTicket += 1;
  }

  #scheduleRender(): void {
    if (!this.#isOpen || this.#renderScheduled) return;
    this.#renderScheduled = true;
    const ticket = this.#renderTicket;
    queueMicrotask(() => {
      if (ticket !== this.#renderTicket) return;
      this.#renderScheduled = false;
      if (!this.#isOpen || !this.isConnected) return;
      this.#renderStage();
    });
  }

  #activeKind(): "image" | "video" | null {
    const item = this.#resolvedItems()[this.#index];
    if (!item) return null;
    return item.kind === "video" ? "video" : "image";
  }

  #switchIndex(nextIdx: number): void {
    this.#index = nextIdx;
    this.#zoom = 1;
    this.#putIndexAttr(nextIdx);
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
    for (const img of this.#stage.querySelectorAll("img")) {
      img.style.transform = clamped === 1 ? "" : `scale(${clamped})`;
    }
  }

  #clearMediaListeners(): void {
    while (this.#mediaCleanups.length > 0) {
      const dispose = this.#mediaCleanups.pop();
      dispose?.();
    }
  }

  #releaseStageMedia(): void {
    this.#stageGen += 1;
    this.#clearMediaListeners();
    for (const el of this.#stage.querySelectorAll("video,audio")) {
      const media = el as HTMLMediaElement;
      if (typeof media.pause === "function") {
        try {
          media.pause();
        } catch {}
      }
      media.removeAttribute("src");
      if (typeof media.load === "function") {
        try {
          media.load();
        } catch {}
      }
    }
    this.#stage.replaceChildren();
    putAttr(this.#stage, "aria-busy", null);
    this.#mountedSig = null;
    this.#mountedIndex = null;
  }

  #teardownOpenState(): void {
    this.#cancelScheduledRender();
    this.#releaseStageMedia();
    this.#unsubLayer?.();
    this.#unsubLayer = undefined;
    this.#unsubKey?.();
    this.#unsubKey = undefined;
    this.#isOpen = false;
  }

  #setOpen(next: boolean, reason: MkLightboxCloseReason, shouldEmit = true, syncRender = true): void {
    if (next === this.#isOpen) return;
    this.#isOpen = next;
    setBoolAttr(this, "open", next, false);

    if (next) {
      this.#returnTarget = snapshotReturnTarget();
      this.#zoom = 1;
      this.style.zIndex = String(nextOverlayZIndex());
      if (syncRender) {
        this.#renderStage();
      } else {
        this.#scheduleRender();
      }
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
        } else if (this.#activeKind() === "image") {
          if (e.key === "+" || e.key === "=") {
            e.preventDefault();
            this.zoomIn();
          } else if (e.key === "-") {
            e.preventDefault();
            this.zoomOut();
          } else if (e.key === "0") {
            e.preventDefault();
            this.resetZoom();
          }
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

  #createLoader(subtle = false): HTMLDivElement {
    return h(
      "div",
      { class: subtle ? "ld sub" : "ld", part: "loading", role: "status", "aria-live": "polite" },
      createKitIconSvg("loader-circle", subtle ? 16 : 20, 2),
    );
  }

  #showStageError(label: string, keepPreview?: HTMLImageElement): void {
    const keepSig = this.#mountedSig;
    if (keepPreview) {
      this.#clearMediaListeners();
      putAttr(this.#stage, "aria-busy", null);
    } else {
      this.#releaseStageMedia();
      this.#mountedSig = keepSig;
    }
    const retryBtn = h(
      "button",
      { type: "button", class: "rb", part: "retry-btn" },
      createKitIconSvg("rotate-cw", 12),
      kitLabels.retry(),
    );
    on(retryBtn, "click", () => this.#renderStage(true));
    const errBox = h(
      "div",
      { class: keepPreview ? "eb ov" : "eb", part: "error", role: "alert" },
      h("span", undefined, kitLabels.loadMediaFailed(label)),
      retryBtn,
    );
    if (keepPreview) {
      this.#stage.replaceChildren(keepPreview, errBox);
    } else {
      this.#stage.replaceChildren(errBox);
    }
  }

  #renderStage(forceRebuild = false): void {
    this.#cancelScheduledRender();
    const list = this.#resolvedItems();
    this.#clampIndex();
    if (list.length > 0) {
      this.#putIndexAttr(this.#index);
    }
    if (this.#mountedIndex !== null && this.#mountedIndex !== this.#index) {
      this.#zoom = 1;
    }
    const item = list[this.#index];
    putAttr(this.#closeBtn, "aria-label", kitLabels.close());

    const multi = list.length > 1;
    this.#prevBtn.hidden = !multi;
    this.#nextBtn.hidden = !multi;
    this.#counter.hidden = !multi;
    if (multi) this.#counter.textContent = `${this.#index + 1} / ${list.length}`;

    if (!item) {
      this.#releaseStageMedia();
      this.#downloadBtn.disabled = true;
      return;
    }
    const resolved = resolveMediaSource(item.src);
    this.#downloadBtn.disabled = !resolved;
    if (!resolved) {
      this.#releaseStageMedia();
      return;
    }

    const kind = item.kind === "video" ? "video" : "image";
    const resolvedPoster = item.poster ? resolveMediaSource(item.poster)?.url : undefined;
    const resolvedPreview = kind === "image" && item.previewSrc ? resolveMediaSource(item.previewSrc)?.url : undefined;
    const hasPreview = Boolean(resolvedPreview && resolvedPreview !== resolved.url);
    const label = item.alt?.trim() || item.name?.trim() || (kind === "video" ? kitLabels.video() : kitLabels.image());
    putAttr(this.#stage, "aria-label", label);

    const isImg = kind === "image";
    this.#zoomOutBtn.hidden = !isImg;
    this.#zoomLabel.hidden = !isImg;
    this.#zoomInBtn.hidden = !isImg;

    const sig = JSON.stringify([
      kind,
      resolved.url,
      resolvedPoster ?? "",
      hasPreview ? resolvedPreview : "",
      Boolean(item.loop),
      Boolean(item.muted),
    ]);

    if (!forceRebuild && this.#mountedSig !== null && this.#mountedSig === sig && this.#stage.childElementCount > 0) {
      this.#mountedIndex = this.#index;
      if (isImg) {
        this.#setZoom(this.#zoom);
        for (const img of this.#stage.querySelectorAll("img")) {
          img.alt = label;
        }
      } else {
        const video = this.#stage.querySelector("video");
        if (video) {
          putAttr(video, "aria-label", label);
        }
      }
      return;
    }

    if (this.#mountedSig !== null && this.#mountedSig !== sig) {
      this.#zoom = 1;
    }
    this.#releaseStageMedia();
    this.#mountedSig = sig;
    this.#mountedIndex = this.#index;
    const gen = this.#stageGen;

    if (kind === "video") {
      const video = h("video", { "aria-label": label });
      const loader = this.#createLoader();
      putAttr(this.#stage, "aria-busy", "true");
      const clearLoading = (): void => {
        if (gen !== this.#stageGen) return;
        loader.remove();
        putAttr(this.#stage, "aria-busy", null);
      };
      this.#mediaCleanups.push(
        on(video, "loadeddata", clearLoading),
        on(video, "canplay", clearLoading),
        on(video, "error", () => {
          if (gen !== this.#stageGen) return;
          this.#showStageError(label);
        }),
      );
      if (resolvedPoster) video.poster = resolvedPoster;
      video.controls = true;
      video.playsInline = true;
      video.autoplay = true;
      if (item.loop) video.loop = true;
      if (item.muted) video.muted = true;
      video.src = resolved.url;
      this.#stage.replaceChildren(video, loader);
      if (video.readyState >= 2) clearLoading();
      try {
        video.play()?.catch(() => {});
      } catch {}
    } else if (hasPreview && resolvedPreview) {
      const previewImg = h("img", { class: "pv", part: "preview-image", alt: label, referrerpolicy: "no-referrer" });
      const fullImg = h("img", { class: "hl", part: "image", alt: label, referrerpolicy: "no-referrer" });
      const loader = this.#createLoader(true);
      let previewFailed = false;
      let fullLoaded = false;
      putAttr(this.#stage, "aria-busy", "true");

      const clearLoading = (): void => {
        loader.remove();
        putAttr(this.#stage, "aria-busy", null);
      };
      const onFullLoad = (): void => {
        if (gen !== this.#stageGen || fullLoaded) return;
        fullLoaded = true;
        previewImg.remove();
        fullImg.classList.remove("hl");
        clearLoading();
        this.#setZoom(this.#zoom);
      };
      const onFullError = (): void => {
        if (gen !== this.#stageGen || fullLoaded) return;
        fullImg.remove();
        clearLoading();
        this.#showStageError(label, previewFailed ? undefined : previewImg);
      };
      this.#mediaCleanups.push(
        on(previewImg, "error", () => {
          if (gen !== this.#stageGen || fullLoaded) return;
          previewFailed = true;
          previewImg.hidden = true;
        }),
        on(fullImg, "load", onFullLoad),
        on(fullImg, "error", onFullError),
      );
      previewImg.src = resolvedPreview;
      fullImg.src = resolved.url;
      this.#stage.replaceChildren(previewImg, fullImg, loader);
      this.#setZoom(this.#zoom);
      if (fullImg.complete && fullImg.naturalWidth > 0) onFullLoad();
    } else {
      const img = h("img", { part: "image", alt: label, referrerpolicy: "no-referrer" });
      const loader = this.#createLoader();
      putAttr(this.#stage, "aria-busy", "true");
      const clearLoading = (): void => {
        if (gen !== this.#stageGen) return;
        loader.remove();
        putAttr(this.#stage, "aria-busy", null);
      };
      this.#mediaCleanups.push(
        on(img, "load", clearLoading),
        on(img, "error", () => {
          if (gen !== this.#stageGen) return;
          this.#showStageError(label);
        }),
      );
      img.src = resolved.url;
      this.#stage.replaceChildren(img, loader);
      this.#setZoom(this.#zoom);
      if (img.complete && img.naturalWidth > 0) clearLoading();
    }
  }
}

defineAttrProps(MkLightboxElementImpl.prototype, [
  ["src", "s", "src"],
  ["alt", "s", "alt"],
  ["poster", "s", "poster"],
]);
