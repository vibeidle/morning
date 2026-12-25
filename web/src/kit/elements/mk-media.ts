import mediaCSS from "../styles/shadow-media.css?raw";
import { coerceNum, defineAttrProps, emit, getAttr, getMorningBridge, h, on, putAttr, setNumAttr, setStrAttr } from "../core/dom";
import { MkElement } from "../core/element";
import { formatBytes, formatDurationMs, kitLabels } from "../core/labels";
import { openLightbox } from "../core/lightbox";
import { acquireMediaSlot, jitteredRetryDelay, MEDIA_RETRY_DELAYS, mediaPoolOf, observeMediaVisibility, withRetryNonce } from "../core/media-queue";
import { watchHostLocale } from "../core/time";
import { getTokenStyleSheet, lazySheet } from "../core/tokens";
import { resolveMediaSource, type ResolvedMediaSource } from "../core/url";
import { createKitIconSvg } from "./mk-icon";

const VALID_KINDS = new Set<string>(["auto", "image", "sticker", "video", "audio", "file"]);
const VIDEO_EXT = new Set(["mp4", "webm", "mov", "m4v"]);
const IMAGE_EXT = new Set(["jpg", "jpeg", "png", "gif", "webp", "avif", "bmp", "svg"]);
const AUDIO_EXT = new Set(["mp3", "wav", "ogg", "m4a", "aac", "flac", "opus"]);
const getMediaStyleSheet = lazySheet(mediaCSS);

const normalizeKind = (raw: string | null): MkMediaKind => (raw && VALID_KINDS.has(raw) ? (raw as MkMediaKind) : "auto");

function urlExtensionKind(url?: string): "image" | "video" | "audio" | undefined {
  if (!url) return undefined;
  const clean = url.split(/[?#]/, 1)[0];
  let target = clean.slice(clean.lastIndexOf("/") + 1);
  if (clean.startsWith("media://")) {
    const rest = clean.slice(8);
    const slash = rest.indexOf("/");
    const auth = slash >= 0 ? rest.slice(0, slash) : rest;
    target = auth.includes(".") ? auth : slash >= 0 ? rest.slice(slash + 1) : "";
  }
  const dot = target.lastIndexOf(".");
  const ext = dot >= 0 ? target.slice(dot + 1).toLowerCase() : "";
  return VIDEO_EXT.has(ext) ? "video" : IMAGE_EXT.has(ext) ? "image" : AUDIO_EXT.has(ext) ? "audio" : undefined;
}

type ResolvedKind = Exclude<MkMediaKind, "auto">;

function resolveKind(explicitKind: MkMediaKind, mediaType: string | undefined, mimeType: string | undefined, rawSrc: string | undefined): ResolvedKind {
  if (explicitKind !== "auto") return explicitKind;
  const type = (mediaType ?? "").trim().toLowerCase();
  const mime = (mimeType ?? "").trim().toLowerCase();
  if (type === "sticker") return "sticker";
  if (type === "image" || mime.startsWith("image/")) return "image";
  if (type === "video" || mime.startsWith("video/")) return "video";
  if (type === "voice" || type === "audio" || mime.startsWith("audio/")) return "audio";
  return !type || type === "file" || type === "auto" ? urlExtensionKind(rawSrc) ?? "file" : "file";
}

function labelForKind(kind: ResolvedKind): string {
  return kind === "image"
    ? kitLabels.image()
    : kind === "sticker"
      ? kitLabels.sticker()
      : kind === "video"
        ? kitLabels.video()
        : kind === "audio"
          ? kitLabels.audio()
          : kitLabels.attachment();
}

/** Autonomous Shadow DOM media renderer with 400px IntersectionObserver, 4-concurrency retries, and singleton lightbox preview. */
export class MkMediaElementImpl extends MkElement implements MkMediaElement {
  static readonly observedAttributes = [
    "src", "kind", "name", "mime-type", "size", "width", "height", "duration-ms", "poster", "compact", "no-lightbox",
  ] as const;

  declare src: string;
  declare name: string;
  declare mimeType: string;
  declare size: number | undefined;
  declare width: number | undefined;
  declare height: number | undefined;
  declare durationMs: number | undefined;
  declare poster: string;
  declare compact: boolean;
  declare noLightbox: boolean;

  readonly #contentHost: HTMLDivElement;
  #media: MkMediaItem | undefined;
  #visible = typeof IntersectionObserver !== "function";
  #status: "loading" | "loaded" | "failed" = "loading";
  #loadState: MkMediaLoadState = "idle";
  #attempt = 0;
  #nonce = 0;
  #granted = false;
  #renderGen = 0;
  #lastKey = "";
  #releaseSlot: (() => void) | undefined;
  #retryTimer: ReturnType<typeof setTimeout> | undefined;
  #unobserveVis: (() => void) | undefined;

  constructor() {
    super();
    const root = this.attachKitShadow([getTokenStyleSheet(), getMediaStyleSheet()]);
    this.#contentHost = h("div");
    root.append(h("div", { class: "f", part: "frame" }, this.#contentHost, h("slot", { name: "actions" })));
  }

  connectedCallback(): void {
    let initial = true;
    this.track(watchHostLocale(() => { if (!initial) this.#render(); }));
    initial = false;
    if (!this.#visible) {
      this.#unobserveVis?.();
      this.#unobserveVis = observeMediaVisibility(this, () => {
        this.#visible = true;
        if (this.isConnected) this.#render();
      });
    }
    this.#render();
  }

  override disconnectedCallback(): void {
    this.#clearTimers();
    this.#unobserveVis?.();
    this.#unobserveVis = undefined;
    super.disconnectedCallback();
  }

  attributeChangedCallback(_name: string, oldValue: string | null, newValue: string | null): void {
    if (oldValue !== newValue && this.isConnected) this.#render();
  }

  get kind(): MkMediaKind { return normalizeKind(getAttr(this, "kind")); }
  set kind(v: MkMediaKind) { setStrAttr(this, "kind", normalizeKind(v)); }

  get media(): MkMediaItem | undefined { return this.#media; }
  set media(v: MkMediaItem | undefined) {
    this.#media = v && typeof v === "object" ? v : undefined;
    if (this.isConnected) this.#render();
  }

  get loadState(): MkMediaLoadState { return this.#loadState; }

  /** Pauses any playing <audio> or <video> element inside this media host. */
  pause(): void {
    const nodes = this.shadowRoot?.querySelectorAll("audio,video");
    if (!nodes) return;
    for (const el of nodes) {
      const media = el as HTMLMediaElement;
      if (typeof media.pause === "function" && !media.paused) {
        try {
          media.pause();
        } catch {}
      }
    }
  }

  /** Resets failure/backoff state and triggers a fresh load attempt. */
  retry(): void {
    this.#clearTimers();
    this.#attempt = 0;
    this.#nonce += 1;
    this.#status = "loading";
    this.#granted = false;
    this.#setLoadState("loading", this.src, resolveKind(this.kind, this.#media?.type, this.mimeType, this.src));
    this.#render();
  }

  /** Opens the document-level singleton lightbox preview for image or video media when allowed. */
  openPreview(): void {
    if (this.noLightbox) return;
    const rawSrc = this.src;
    if (!resolveMediaSource(rawSrc)) return;
    const kind = resolveKind(this.kind, this.#media?.type, this.mimeType, rawSrc);
    if (kind !== "image" && kind !== "video") return;
    openLightbox({
      src: rawSrc,
      kind,
      alt: this.name || labelForKind(kind),
      poster: this.poster || undefined,
      width: this.width,
      height: this.height,
      trigger: this,
    });
  }

  #clearTimers(): void {
    if (this.#retryTimer !== undefined) {
      clearTimeout(this.#retryTimer);
      this.#retryTimer = undefined;
    }
    this.#releaseSlot?.();
    this.#releaseSlot = undefined;
  }

  #setLoadState(next: MkMediaLoadState, rawSrc: string, kind: ResolvedKind): void {
    if (this.#loadState === next) return;
    this.#loadState = next;
    putAttr(this, "data-load-state", next);
    if (this.isConnected) {
      emit<MkMediaLoadStateDetail>(this, "mk-load-state", { loadState: next, src: rawSrc, kind });
    }
  }

  #syncReset(key: string): void {
    if (key === this.#lastKey) return;
    this.#lastKey = key;
    this.#clearTimers();
    this.#attempt = this.#nonce = 0;
    this.#status = "loading";
    this.#granted = false;
  }

  #acquire(resolved: ResolvedMediaSource): string | undefined {
    if (this.#status === "loaded") return withRetryNonce(resolved.url, this.#nonce);
    if (!this.#visible || this.#status !== "loading" || this.#retryTimer !== undefined) return undefined;
    if (!this.#granted && !this.#releaseSlot) {
      let sync = true;
      this.#releaseSlot = acquireMediaSlot(mediaPoolOf(resolved.url, resolved.isMediaRef), () => {
        this.#granted = true;
        if (!sync && this.isConnected) this.#render();
      });
      sync = false;
    }
    return this.#granted ? withRetryNonce(resolved.url, this.#nonce) : undefined;
  }

  #onLoad(rawSrc: string, kind: ResolvedKind, inPlace?: () => void): void {
    this.#releaseSlot?.();
    this.#releaseSlot = undefined;
    const alreadyLoaded = this.#status === "loaded";
    this.#status = "loaded";
    this.#setLoadState("loaded", rawSrc, kind);
    inPlace?.();
    if (!alreadyLoaded) {
      emit<MkMediaLoadDetail>(this, "mk-load", { src: rawSrc, kind });
    }
  }

  #onError(rawSrc: string, kind: ResolvedKind): void {
    if (this.#retryTimer !== undefined) return;
    this.#releaseSlot?.();
    this.#releaseSlot = undefined;
    this.#granted = false;
    if (this.#attempt >= MEDIA_RETRY_DELAYS.length) {
      this.#status = "failed";
      this.#setLoadState("error", rawSrc, kind);
      emit<MkMediaErrorDetail>(this, "mk-error", { src: rawSrc, kind, status: "failed" });
      this.#render();
      return;
    }
    const key = this.#lastKey;
    this.#retryTimer = setTimeout(() => {
      this.#retryTimer = undefined;
      if (!this.isConnected || this.#lastKey !== key) return;
      this.#attempt += 1;
      this.#nonce += 1;
      this.#render();
    }, jitteredRetryDelay(this.#attempt));
  }

  #render(): void {
    this.#renderGen += 1;
    const rawSrc = this.src;
    const kind = resolveKind(this.kind, this.#media?.type, this.mimeType, rawSrc);
    const displayName = this.name || labelForKind(kind);
    const resolved = resolveMediaSource(rawSrc);

    if (kind === "file") {
      this.#syncReset(`file:${resolved?.url ?? ""}`);
      this.#setLoadState(resolved ? "loaded" : "idle", rawSrc, kind);
      this.#contentHost.replaceChildren(this.#renderFileCard(rawSrc, displayName, resolved));
      return;
    }
    if (!resolved) {
      this.#syncReset("");
      this.#setLoadState("idle", rawSrc, kind);
      this.#contentHost.replaceChildren(this.#renderUnavailable(kitLabels.mediaUnavailable(labelForKind(kind)), false));
      return;
    }
    if (kind === "video") {
      const rawPoster = this.poster;
      const resolvedPoster = rawPoster ? resolveMediaSource(rawPoster) : undefined;
      this.#syncReset(`video:${resolved.url}|poster:${resolvedPoster?.url ?? ""}`);
      if (!resolvedPoster) this.#setLoadState("loaded", rawSrc, kind);
      else this.#setLoadState(this.#status === "loaded" ? "loaded" : this.#status === "failed" ? "error" : "loading", rawSrc, kind);
      this.#contentHost.replaceChildren(this.#renderVideoCover(rawSrc, displayName, rawPoster, resolvedPoster));
      return;
    }
    this.#syncReset(`${kind}:${resolved.url}`);
    this.#setLoadState(this.#status === "loaded" ? "loaded" : this.#status === "failed" ? "error" : "loading", rawSrc, kind);
    this.#contentHost.replaceChildren(
      this.#status === "failed"
        ? this.#renderUnavailable(kitLabels.loadMediaFailed(displayName), true)
        : kind === "audio"
          ? this.#renderAudio(rawSrc, displayName, resolved)
          : this.#renderImage(rawSrc, displayName, resolved, kind),
    );
  }

  #renderUnavailable(label: string, canRetry: boolean): HTMLDivElement {
    const btn = canRetry ? h("button", { type: "button", class: "rb", part: "retry-btn" }, createKitIconSvg("rotate-cw", 12), kitLabels.retry()) : null;
    if (btn) on(btn, "click", () => this.retry());
    return h("div", { class: "u", part: "unavailable" }, createKitIconSvg("image-off", 16), h("span", undefined, label), btn);
  }

  #renderImage(rawSrc: string, displayName: string, resolved: ResolvedMediaSource, kind: "image" | "sticker"): HTMLDivElement {
    const activeUrl = this.#acquire(resolved);
    const loading = this.#status === "loading";
    const flags = `${this.compact ? " c" : ""}${kind === "sticker" ? " s" : ""}`;
    const wrap = h("div", { class: `w${loading ? " l" : ""}${flags}`, "aria-busy": loading ? "true" : undefined });
    const img = h("img", { class: `im${flags}${loading ? " hl" : ""}`, part: "image", alt: displayName, referrerpolicy: "no-referrer" });

    let previewBtn: HTMLButtonElement | undefined;
    if (kind !== "sticker" && !this.noLightbox) {
      previewBtn = h("button", { type: "button", class: "img-btn", "aria-label": kitLabels.viewFullImage(displayName) }, img);
      previewBtn.disabled = loading;
      on(previewBtn, "click", () => {
        const clickEv = emit<MkMediaClickDetail>(
          this,
          "mk-media-click",
          {
            src: rawSrc,
            kind,
            alt: displayName,
            ...(this.width ? { width: this.width } : {}),
            ...(this.height ? { height: this.height } : {}),
            ...(this.#media ? { media: this.#media } : {}),
          },
          true,
        );
        if (!clickEv.defaultPrevented) {
          openLightbox({ src: rawSrc, kind: "image", alt: displayName, trigger: previewBtn });
        }
      });
      wrap.append(previewBtn);
    } else {
      on(img, "click", () => {
        emit<MkMediaClickDetail>(
          this,
          "mk-media-click",
          {
            src: rawSrc,
            kind,
            alt: displayName,
            ...(this.width ? { width: this.width } : {}),
            ...(this.height ? { height: this.height } : {}),
            ...(this.#media ? { media: this.#media } : {}),
          },
          true,
        );
      });
      wrap.append(img);
    }

    const gen = this.#renderGen;
    const done = (): void => {
      if (gen !== this.#renderGen) return;
      this.#onLoad(rawSrc, kind, () => {
        wrap.classList.remove("l");
        putAttr(wrap, "aria-busy", null);
        img.classList.remove("hl");
        if (previewBtn) previewBtn.disabled = false;
      });
    };
    on(img, "load", done);
    on(img, "error", () => { if (gen === this.#renderGen && activeUrl) this.#onError(rawSrc, kind); });
    if (activeUrl) {
      img.src = activeUrl;
      if (img.complete && img.naturalWidth > 0) done();
    }
    return wrap;
  }

  #renderVideoCover(rawSrc: string, displayName: string, rawPoster: string, resolvedPoster: ResolvedMediaSource | undefined): HTMLButtonElement {
    const compact = this.compact;
    const duration = formatDurationMs(this.durationMs);
    const sizeText = formatBytes(this.size);
    const details = [duration, sizeText].filter(Boolean).join(kitLabels.separator());
    const btn = h("button", { type: "button", class: `v${compact ? " c" : ""}`, part: "video-cover", "aria-label": kitLabels.playVideo(displayName, details) });
    if (!compact && this.width && this.height) btn.style.aspectRatio = `${this.width} / ${this.height}`;

    if (resolvedPoster && this.#status !== "failed") {
      const url = this.#acquire(resolvedPoster);
      if (url) {
        const gen = this.#renderGen;
        const img = h("img", { alt: "", referrerpolicy: "no-referrer", class: this.#status === "loading" ? "hl" : undefined });
        const done = (): void => {
          if (gen !== this.#renderGen) return;
          this.#onLoad(rawPoster, "video", () => img.classList.remove("hl"));
        };
        on(img, "load", done);
        on(img, "error", () => { if (gen === this.#renderGen) this.#onError(rawPoster, "video"); });
        img.src = url;
        if (img.complete && img.naturalWidth > 0) done();
        btn.append(img);
      }
    }
    btn.append(h("span", { class: "po" }, h("span", { class: "pp" }, createKitIconSvg("play", compact ? 14 : 20))));
    if (!compact && (duration || sizeText)) {
      btn.append(h("span", { class: "vm" }, h("span", undefined, duration), h("span", undefined, sizeText)));
    }
    on(btn, "click", () => {
      const clickEv = emit<MkMediaClickDetail>(
        this,
        "mk-media-click",
        {
          src: rawSrc,
          kind: "video",
          alt: displayName,
          ...(rawPoster ? { poster: rawPoster } : {}),
          ...(this.width ? { width: this.width } : {}),
          ...(this.height ? { height: this.height } : {}),
          ...(this.#media ? { media: this.#media } : {}),
        },
        true,
      );
      if (!clickEv.defaultPrevented && !this.noLightbox) {
        openLightbox({
          src: rawSrc,
          kind: "video",
          alt: displayName,
          poster: rawPoster || undefined,
          width: this.width,
          height: this.height,
          trigger: btn,
        });
      }
    });
    return btn;
  }

  #renderAudio(rawSrc: string, displayName: string, resolved: ResolvedMediaSource): HTMLAudioElement {
    const gen = this.#renderGen;
    const activeUrl = this.#acquire(resolved);
    const audio = h("audio", { class: "au", part: "audio", preload: "metadata", "aria-label": displayName });
    audio.controls = true;
    on(audio, "loadedmetadata", () => { if (gen === this.#renderGen) this.#onLoad(rawSrc, "audio"); });
    on(audio, "error", () => { if (gen === this.#renderGen && activeUrl) this.#onError(rawSrc, "audio"); });
    if (activeUrl) audio.src = activeUrl;
    return audio;
  }

  #renderFileCard(rawSrc: string, displayName: string, resolved: ResolvedMediaSource | undefined): HTMLElement {
    const subText = !resolved ? kitLabels.attachmentUnavailable() : formatBytes(this.size) || this.mimeType || kitLabels.file();
    const iconBox = h("span", { class: "fi" }, createKitIconSvg("file-text", 16));
    const body = h("span", { class: "fb" }, h("span", { class: "file-name" }, displayName), h("span", { class: "fs" }, subText));
    if (!resolved) return h("div", { class: "fc", part: "file-card" }, iconBox, body);

    const link = h("a", { class: "fc", part: "file-card", target: "_blank", rel: "noopener noreferrer", referrerpolicy: "no-referrer" }, iconBox, body);
    link.href = resolved.url;
    on(link, "click", ((clickEvent: MouseEvent) => {
      if (emit<MkMediaSaveDetail>(this, "mk-save", { src: rawSrc, name: displayName }, true).defaultPrevented) {
        clickEvent.preventDefault();
        return;
      }
      const bridge = getMorningBridge();
      if (resolved.isMediaRef) {
        clickEvent.preventDefault();
        if (bridge?.files && typeof bridge.files.save === "function") {
          void bridge.files.save({ ref: rawSrc, name: displayName }).catch(() => {
            bridge.ui?.toast?.({ kind: "error", message: kitLabels.saveFailed() }).catch(() => {});
          });
        }
        return;
      }
      if (bridge && typeof bridge.openExternal === "function") {
        clickEvent.preventDefault();
        void bridge.openExternal(resolved.url).catch(() => {});
      }
    }) as EventListener);
    return link;
  }
}

for (const [prop, attrName, mediaKey, isNum, allowZero] of [
  ["src", "src", "url", false, false],
  ["name", "name", "name", false, false],
  ["mimeType", "mime-type", "mimeType", false, false],
  ["poster", "poster", "thumbnail", false, false],
  ["size", "size", "size", true, true],
  ["width", "width", "width", true, false],
  ["height", "height", "height", true, false],
  ["durationMs", "duration-ms", "durationMs", true, false],
] as const) {
  Object.defineProperty(MkMediaElementImpl.prototype, prop, {
    enumerable: true,
    configurable: true,
    get(this: MkMediaElementImpl): unknown {
      const a = getAttr(this, attrName);
      return isNum ? coerceNum(a !== null ? a : this.media?.[mediaKey], allowZero) : a ?? (this.media?.[mediaKey] as string | undefined) ?? "";
    },
    set(this: MkMediaElementImpl, v: unknown): void {
      if (isNum) setNumAttr(this, attrName, v, allowZero);
      else setStrAttr(this, attrName, v);
    },
  });
}

defineAttrProps(MkMediaElementImpl.prototype, [
  ["compact", "b", "compact", false],
  ["noLightbox", "b", "no-lightbox", false],
]);
