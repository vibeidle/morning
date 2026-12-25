import { renderChart } from "./charts";
import { kitClient } from "./core/client";
import { scheduleUndefinedDiagnostics } from "./core/diagnostics";
import { bindDialog } from "./core/dialog";
import { initEscapeArbitration } from "./core/escape";
import { isForceFallback } from "./core/flags";
import { openLightbox } from "./core/lightbox";
import { pauseAllMedia } from "./core/media-control";
import { ensureKitRouter } from "./core/router";
import { sanitizeHTML } from "./core/sanitize";
import { formatTime } from "./core/time";
import { initTriggerTracker } from "./core/trigger";
import { MkAvatarElementImpl } from "./elements/mk-avatar";
import { MkComposerElementImpl } from "./elements/mk-composer";
import { MkDrawerElementImpl } from "./elements/mk-drawer";
import { MkIconElementImpl } from "./elements/mk-icon";
import { MkLightboxElementImpl } from "./elements/mk-lightbox";
import { MkMarkdownElementImpl } from "./elements/mk-markdown";
import { MkMediaElementImpl } from "./elements/mk-media";
import { MkMenuElementImpl } from "./elements/mk-menu";
import { MkPopoverElementImpl } from "./elements/mk-popover";
import { MkScrollViewElementImpl } from "./elements/mk-scroll-view";
import { MkSplitPaneElementImpl } from "./elements/mk-split-pane";
import { MkTimeElementImpl } from "./elements/mk-time";

const KIT_BUILD: string = typeof __MORNING_KIT_BUILD__ === "string" ? __MORNING_KIT_BUILD__ : "dev";

const KIT_ELEMENTS: readonly MorningKitTagName[] = Object.freeze([
  "mk-avatar",
  "mk-composer",
  "mk-drawer",
  "mk-icon",
  "mk-lightbox",
  "mk-markdown",
  "mk-media",
  "mk-menu",
  "mk-popover",
  "mk-scroll-view",
  "mk-split-pane",
  "mk-time",
] as const);
const KIT_ELEMENT_SET: ReadonlySet<string> = new Set<string>(KIT_ELEMENTS);

function defineElement(tag: MorningKitTagName, ctor: CustomElementConstructor): void {
  if (typeof customElements !== "undefined" && !customElements.get(tag)) {
    customElements.define(tag, ctor);
  }
}

function bootstrapMorningKit(): void {
  void isForceFallback();
  initTriggerTracker();
  initEscapeArbitration();
  ensureKitRouter();

  defineElement("mk-avatar", MkAvatarElementImpl);
  defineElement("mk-composer", MkComposerElementImpl);
  defineElement("mk-drawer", MkDrawerElementImpl);
  defineElement("mk-icon", MkIconElementImpl);
  defineElement("mk-lightbox", MkLightboxElementImpl);
  defineElement("mk-markdown", MkMarkdownElementImpl);
  defineElement("mk-media", MkMediaElementImpl);
  defineElement("mk-menu", MkMenuElementImpl);
  defineElement("mk-popover", MkPopoverElementImpl);
  defineElement("mk-scroll-view", MkScrollViewElementImpl);
  defineElement("mk-split-pane", MkSplitPaneElementImpl);
  defineElement("mk-time", MkTimeElementImpl);

  const runtime: MorningKitRuntime = Object.freeze({
    build: KIT_BUILD,
    elements: KIT_ELEMENTS,
    has(tag: MorningKitTagName | (string & {})): boolean {
      return typeof tag === "string" && KIT_ELEMENT_SET.has(tag);
    },
    client: kitClient,
    chart: renderChart,
    openLightbox,
    bindDialog,
    pauseAllMedia,
    sanitizeHTML,
    formatTime(
      value: string | number | undefined,
      options?: { mode?: MkTimeMode; locale?: string; seconds?: boolean },
    ): string {
      return formatTime(value, options);
    },
  });

  if (typeof window !== "undefined" && !("morningKit" in window)) {
    Object.defineProperty(window, "morningKit", {
      value: runtime,
      enumerable: true,
      configurable: false,
      writable: false,
    });
  }

  scheduleUndefinedDiagnostics(KIT_BUILD);
}

bootstrapMorningKit();
