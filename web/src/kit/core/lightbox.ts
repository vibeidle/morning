import lightboxCSS from "../styles/shadow-lightbox.css?raw";
import { createKitIconSvg } from "../elements/mk-icon";
import { bindDialog } from "./dialog";
import { h, on, putAttr } from "./dom";
import { applyShadowStyles } from "./element";
import { kitLabels } from "./labels";
import { withRetryNonce } from "./media-queue";
import { getTokenStyleSheet, lazySheet } from "./tokens";
import { resolveMediaSource } from "./url";

const getLightboxStyleSheet = lazySheet(lightboxCSS);

interface LightboxSingleton {
  host: HTMLDivElement;
  dialog: HTMLDialogElement;
  stage: HTMLDivElement;
  closeBtn: HTMLButtonElement;
  controller: MorningKitDialogController;
}

let singleton: LightboxSingleton | null = null;

function ensureLightbox(): LightboxSingleton | null {
  if (typeof document === "undefined" || !document.body) return null;
  if (singleton?.host.isConnected) return singleton;
  singleton?.controller.dispose();
  singleton = null;

  const host = h("div", { "data-mk-overlay-host": "lightbox" });
  const shadow = host.attachShadow({ mode: "open" });
  applyShadowStyles(shadow, [getTokenStyleSheet(), getLightboxStyleSheet()]);

  const stage = h("div", { class: "st" });
  const closeBtn = h("button", { type: "button", class: "close-btn" }, createKitIconSvg("x", 16, 2));
  const dialog = h("dialog", { part: "lightbox" }, stage, closeBtn);
  shadow.append(dialog);
  document.body.append(host);

  const controller = bindDialog(dialog, { closeOnBackdrop: true, onClose: () => stage.replaceChildren() });
  on(closeBtn, "click", () => controller.close());
  return (singleton = { host, dialog, stage, closeBtn, controller });
}

/** Opens the document-level Shadow <dialog> lightbox for a validated image or video source. */
export function openLightbox(options: MorningKitLightboxOptions): void {
  if (!options || typeof options.src !== "string") return;
  const resolved = resolveMediaSource(options.src);
  if (!resolved) return;
  const inst = ensureLightbox();
  if (!inst) return;

  const kind = options.kind === "video" ? "video" : "image";
  const label = options.alt?.trim() || (kind === "video" ? kitLabels.video() : kitLabels.image());
  const resolvedPoster = options.poster ? resolveMediaSource(options.poster)?.url : undefined;

  putAttr(inst.closeBtn, "aria-label", kitLabels.close());
  putAttr(inst.dialog, "aria-label", label);

  if (kind === "video") {
    const validSize = typeof options.width === "number" && typeof options.height === "number" && Number.isFinite(options.width) && Number.isFinite(options.height) && options.width > 0 && options.height > 0;
    const renderVideo = (attempt: number): void => {
      const video = h("video", { "aria-label": label });
      video.src = withRetryNonce(resolved.url, attempt);
      if (resolvedPoster) video.poster = resolvedPoster;
      video.preload = "auto";
      if (validSize && options.width && options.height) {
        video.width = options.width;
        video.height = options.height;
        video.style.aspectRatio = `${options.width} / ${options.height}`;
        video.style.width = `min(calc(100vw - 48px), calc((100vh - 48px) * ${options.width / options.height}), ${options.width}px)`;
        video.style.height = "auto";
      }
      video.controls = video.autoplay = video.playsInline = true;
      on(video, "error", () => {
        const retry = h("button", { type: "button", class: "rb" }, kitLabels.retry());
        on(retry, "click", () => renderVideo(attempt + 1));
        inst.stage.replaceChildren(h("div", { class: "eb" }, h("span", undefined, kitLabels.loadMediaFailed(label)), retry));
      });
      inst.stage.replaceChildren(video);
    };
    renderVideo(0);
  } else {
    const img = h("img", { alt: label, referrerpolicy: "no-referrer" });
    img.src = resolved.url;
    inst.stage.replaceChildren(img);
  }
  inst.controller.open(options.trigger);
}
