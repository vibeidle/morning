import splitPaneCSS from "../styles/shadow-split-pane.css?raw";
import { defineAttrProps, emit, getAttr, getMorningBridge, h, on, parseBoolAttr, putAttr, rect, setBoolAttr, setStrAttr } from "../core/dom";
import { MkElement } from "../core/element";
import { hasOpenModalDialog } from "../core/escape";
import { getTokenStyleSheet, lazySheet } from "../core/tokens";

const DEF_SW_PX = 236;
const DEF_BP = 960;
const STEP_PX = 16;

const getSplitPaneStyleSheet = lazySheet(splitPaneCSS);

/** Autonomous Shadow DOM 3-column split pane with Light DOM slots, host subnav sync, resize handle, and C-13 Escape arbitration. */
export class MkSplitPaneElementImpl extends MkElement implements MkSplitPaneElement {
  static readonly observedAttributes = [
    "sidebar-width", "min-sidebar-width", "max-sidebar-width", "aside-width",
    "resizable", "sidebar-open", "aside-open", "dock-breakpoint", "sync-subnav",
  ] as const;

  declare minSidebarWidth: number;
  declare maxSidebarWidth: number;
  declare asideWidth: string;
  declare resizable: boolean;
  declare asideOpen: boolean;
  declare dockBreakpoint: number;
  declare syncSubnav: boolean;

  readonly #root: HTMLDivElement;
  readonly #sidebar: HTMLElement;
  readonly #handle: HTMLDivElement;
  readonly #main: HTMLElement;
  readonly #aside: HTMLElement;
  readonly #scrim: HTMLDivElement;

  #hostSubnav: MorningViewSubnav | undefined;
  #unsubCtx: (() => void) | undefined;
  #measuredW = 0;
  #docked = true;
  #stopDrag: (() => void) | undefined;

  constructor() {
    super();
    const shadow = this.attachKitShadow([getTokenStyleSheet(), getSplitPaneStyleSheet()]);
    this.#sidebar = h("aside", { class: "s", part: "sidebar" }, h("slot", { name: "sidebar" }));
    this.#handle = h("div", { class: "h", part: "handle", role: "separator", "aria-orientation": "vertical", tabindex: "0" });
    this.#main = h("div", { class: "m", part: "main" }, h("slot"));
    this.#aside = h("aside", { class: "a", part: "aside" }, h("slot", { name: "aside" }));
    this.#scrim = h("div", { class: "sc", part: "scrim", "aria-hidden": "true" });
    this.#root = h("div", { class: "r", part: "root", "data-docked": "true" }, this.#sidebar, this.#handle, this.#main, this.#aside, this.#scrim);
    shadow.append(this.#root);

    on(this.#scrim, "click", () => this.#dismiss("scrim"));
    on(this.#handle, "pointerdown", ((e: PointerEvent) => this.#startDrag(e)) as EventListener);
    on(this.#handle, "keydown", ((e: KeyboardEvent) => this.#onHandleKey(e)) as EventListener);
  }

  connectedCallback(): void {
    this.#bindHost();
    if (typeof ResizeObserver === "function") {
      const ro = new ResizeObserver((entries) => {
        const w = entries[entries.length - 1]?.contentRect.width ?? 0;
        if (w > 0) {
          this.#measuredW = w;
          this.#render();
        }
      });
      ro.observe(this);
      this.track(() => ro.disconnect());
    }
    if (typeof window !== "undefined") {
      this.track(on(window, "keydown", this.#onWinKey as EventListener, false));
    }
    this.track(() => {
      this.#unsubCtx?.();
      this.#unsubCtx = undefined;
      this.#stopDrag?.();
      this.#stopDrag = undefined;
    });
    this.#render();
  }

  attributeChangedCallback(name: string, oldVal: string | null, newVal: string | null): void {
    if (oldVal === newVal || !this.isConnected) return;
    if (name === "sync-subnav") this.#bindHost();
    this.#render();
  }

  get sidebarWidth(): string { return getAttr(this, "sidebar-width") || `${this.#clamp(DEF_SW_PX)}px`; }
  set sidebarWidth(v: string) { setStrAttr(this, "sidebar-width", v); }

  get sidebarOpen(): boolean { return this.#hostSubnav ? this.#hostSubnav.open : parseBoolAttr(this, "sidebar-open", true); }
  set sidebarOpen(v: boolean) {
    const next = Boolean(v);
    if (this.isConnected) {
      this.#setSidebar(next, "api");
      return;
    }
    setBoolAttr(this, "sidebar-open", next, true);
  }

  /** Opens or closes the sidebar pane, forwarding to morning.ui.setSubnavOpen when host subnav sync is active. */
  setSidebarOpen(open: boolean): void { this.#setSidebar(Boolean(open), "api"); }

  /** Opens or closes the aside pane and dispatches mk-aside-change when state changes. */
  setAsideOpen(open: boolean): void { this.#setAside(Boolean(open), "api"); }

  /** Resets the sidebar width to the clamped default width and emits mk-resize if the numeric width changed. */
  resetSidebarWidth(): void {
    const prev = this.#curPx();
    putAttr(this, "sidebar-width", null);
    this.#render();
    const next = this.#clamp(DEF_SW_PX);
    if (next !== prev) emit<MkResizeDetail>(this, "mk-resize", { sidebarWidth: next });
  }

  #bindHost(): void {
    this.#unsubCtx?.();
    this.#unsubCtx = undefined;
    this.#hostSubnav = undefined;
    if (!this.syncSubnav) return;
    const bridge = getMorningBridge();
    if (!bridge || typeof bridge.onContext !== "function") return;
    if (bridge.context?.subnav) {
      this.#hostSubnav = { docked: Boolean(bridge.context.subnav.docked), open: Boolean(bridge.context.subnav.open) };
      this.#docked = this.#hostSubnav.docked;
    }
    let initial = true;
    this.#unsubCtx = bridge.onContext((ctx) => {
      if (!ctx.subnav) {
        if (this.#hostSubnav) {
          this.#hostSubnav = undefined;
          this.#render();
        }
        return;
      }
      const nextDocked = Boolean(ctx.subnav.docked);
      const nextOpen = Boolean(ctx.subnav.open);
      const changed = nextOpen !== this.sidebarOpen || nextDocked !== this.#docked;
      this.#hostSubnav = { docked: nextDocked, open: nextOpen };
      this.#docked = nextDocked;
      this.#render();
      if (!initial && changed) {
        emit<MkSidebarChangeDetail>(this, "mk-sidebar-change", { open: nextOpen, docked: nextDocked, source: "host" });
      }
    });
    initial = false;
  }

  #isDocked(): boolean {
    if (this.#hostSubnav) return this.#hostSubnav.docked;
    const w = this.#measuredW || rect(this).width || (typeof window !== "undefined" ? window.innerWidth : DEF_BP);
    return w >= this.dockBreakpoint;
  }

  #setSidebar(next: boolean, source: MkSplitPaneSidebarSource): void {
    const prev = this.sidebarOpen;
    const docked = this.#isDocked();
    if (this.#hostSubnav) {
      this.#hostSubnav = { docked, open: next };
      void getMorningBridge()?.ui?.setSubnavOpen?.(next).catch(() => {});
    }
    setBoolAttr(this, "sidebar-open", next, true);
    this.#render();
    if (next !== prev) emit<MkSidebarChangeDetail>(this, "mk-sidebar-change", { open: next, docked, source });
  }

  #setAside(next: boolean, source: MkSplitPaneAsideSource): void {
    const prev = this.asideOpen;
    setBoolAttr(this, "aside-open", next, false);
    this.#render();
    if (next !== prev) emit<MkAsideChangeDetail>(this, "mk-aside-change", { open: next, source });
  }

  #dismiss(source: "scrim" | "escape"): boolean {
    if (this.#isDocked()) return false;
    if (this.asideOpen) {
      this.#setAside(false, source);
      if (source === "scrim" && this.sidebarOpen) this.#setSidebar(false, source);
      return true;
    }
    if (this.sidebarOpen) {
      this.#setSidebar(false, source);
      return true;
    }
    return false;
  }

  readonly #onWinKey = (event: KeyboardEvent): void => {
    if (event.key !== "Escape" || event.defaultPrevented || hasOpenModalDialog()) return;
    if (this.#dismiss("escape")) event.preventDefault();
  };

  #clamp(px: number): number {
    const min = this.minSidebarWidth;
    return Math.round(Math.min(Math.max(min, this.maxSidebarWidth), Math.max(min, px)));
  }

  #curPx(): number {
    const w = rect(this.#sidebar).width;
    if (w > 0) return Math.round(w);
    const n = Number.parseFloat(this.sidebarWidth);
    return Number.isFinite(n) && n > 0 ? Math.round(n) : this.#clamp(DEF_SW_PX);
  }

  #resizeTo(rawPx: number): void {
    const clamped = this.#clamp(rawPx);
    const prev = this.#curPx();
    this.sidebarWidth = `${clamped}px`;
    this.#render();
    if (clamped !== prev) emit<MkResizeDetail>(this, "mk-resize", { sidebarWidth: clamped });
  }

  #startDrag(event: PointerEvent): void {
    if (!this.resizable || !this.#docked || !this.sidebarOpen || event.button !== 0) return;
    event.preventDefault();
    this.#stopDrag?.();
    const startX = event.clientX;
    const startW = this.#curPx();
    const rtl = typeof getComputedStyle === "function" && getComputedStyle(this).direction === "rtl";
    this.#handle.classList.add("d");
    try { this.#handle.setPointerCapture?.(event.pointerId); } catch {}
    const stop = (): void => { this.#stopDrag?.(); this.#stopDrag = undefined; };
    const offMove = on(window, "pointermove", ((e: PointerEvent) => this.#resizeTo(startW + (rtl ? startX - e.clientX : e.clientX - startX))) as EventListener);
    const offUp = on(window, "pointerup", stop);
    const offCancel = on(window, "pointercancel", stop);
    this.#stopDrag = () => {
      this.#handle.classList.remove("d");
      offMove();
      offUp();
      offCancel();
    };
  }

  #onHandleKey(event: KeyboardEvent): void {
    if (!this.resizable || !this.#docked || !this.sidebarOpen) return;
    if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
    event.preventDefault();
    this.#resizeTo(this.#curPx() + (event.key === "ArrowRight" ? STEP_PX : -STEP_PX));
  }

  #render(): void {
    const docked = (this.#docked = this.#isDocked());
    const sOpen = this.sidebarOpen;
    const aOpen = this.asideOpen;
    const sOv = !docked && sOpen;
    const aOv = !docked && aOpen;
    const hasOv = sOv || aOv;

    putAttr(this.#root, "data-docked", String(docked));
    this.#root.style.setProperty("--_sw", this.sidebarWidth);
    this.#root.style.setProperty("--_aw", this.asideWidth);
    this.#sidebar.hidden = !sOpen;
    this.#handle.hidden = !(this.resizable && docked && sOpen);
    this.#aside.hidden = !aOpen;
    this.#scrim.hidden = !hasOv;

    const min = this.minSidebarWidth;
    putAttr(this.#handle, "aria-valuemin", String(min));
    putAttr(this.#handle, "aria-valuemax", String(Math.max(min, this.maxSidebarWidth)));
    putAttr(this.#handle, "aria-valuenow", String(this.#curPx()));

    let mainInert = false;
    if (hasOv && "inert" in this.#main) {
      this.#main.inert = true;
      mainInert = this.#main.inert === true;
    } else if ("inert" in this.#main) {
      this.#main.inert = false;
    }
    putAttr(this.#main, "inert", mainInert ? "" : null);

    for (const [pane, ov] of [[this.#sidebar, sOv], [this.#aside, aOv]] as const) {
      putAttr(pane, "role", ov ? "dialog" : null);
      putAttr(pane, "aria-modal", ov && mainInert ? "true" : null);
    }
  }
}

defineAttrProps(MkSplitPaneElementImpl.prototype, [
  ["minSidebarWidth", "n", "min-sidebar-width", 180],
  ["maxSidebarWidth", "n", "max-sidebar-width", 420],
  ["asideWidth", "s", "aside-width", "320px"],
  ["resizable", "b", "resizable", false],
  ["asideOpen", "b", "aside-open", false],
  ["dockBreakpoint", "n", "dock-breakpoint", DEF_BP],
  ["syncSubnav", "b", "sync-subnav", true],
]);
