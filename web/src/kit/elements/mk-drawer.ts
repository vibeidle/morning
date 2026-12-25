import drawerCSS from "../styles/shadow-drawer.css?raw";
import { defineAttrProps, emit, getAttr, h, on, putAttr, setBoolAttr, setStrAttr } from "../core/dom";
import { MkElement } from "../core/element";
import { nextOverlayZIndex, registerCloseLayer } from "../core/escape";
import { kitLabels } from "../core/labels";
import { getTokenStyleSheet, lazySheet } from "../core/tokens";
import { restoreReturnTarget, snapshotReturnTarget } from "../core/trigger";
import { createKitIconSvg } from "./mk-icon";

const getDrawerStyleSheet = lazySheet(drawerCSS);
const VALID_SIDES = new Set<MkDrawerSide>(["left", "right", "bottom"]);

function parseSide(raw: string | null | undefined): MkDrawerSide {
  return raw && VALID_SIDES.has(raw as MkDrawerSide) ? (raw as MkDrawerSide) : "right";
}

/** Autonomous Shadow DOM slide-over drawer with unified LIFO Escape/CloseWatcher stacking and focus restoration. */
export class MkDrawerElementImpl extends MkElement implements MkDrawerElement {
  static readonly observedAttributes = [
    "open",
    "side",
    "size",
    "label",
    "dismiss-on-backdrop",
    "dismiss-on-escape",
    "modal",
  ] as const;

  declare size: string;
  declare label: string;
  declare dismissOnBackdrop: boolean;
  declare dismissOnEscape: boolean;
  declare modal: boolean;

  readonly #backdrop: HTMLDivElement;
  readonly #panel: HTMLDivElement;
  readonly #closeBtn: HTMLButtonElement;

  #isOpen = false;
  #unsubLayer: (() => void) | undefined;
  #returnTarget: HTMLElement | null = null;

  constructor() {
    super();
    const shadow = this.attachKitShadow([getTokenStyleSheet(), getDrawerStyleSheet()]);
    this.#backdrop = h("div", { class: "bk", part: "backdrop" });
    this.#closeBtn = h("button", { type: "button", class: "cb", part: "close-btn" }, createKitIconSvg("x", 15, 2));
    const header = h("div", { class: "hd", part: "header" }, h("slot", { name: "header" }), this.#closeBtn);
    const body = h("div", { class: "bd", part: "body" }, h("slot"));
    const footer = h("div", { class: "ft", part: "footer" }, h("slot", { name: "footer" }));
    this.#panel = h("div", { class: "pn", part: "panel", role: "dialog", tabindex: "-1" }, header, body, footer);
    shadow.append(this.#backdrop, this.#panel);

    on(this.#backdrop, "click", () => {
      if (this.dismissOnBackdrop) this.#setOpen(false, "backdrop");
    });
    on(this.#closeBtn, "click", () => {
      this.#setOpen(false, "close-button");
    });
  }

  connectedCallback(): void {
    this.#sync();
    this.track(() => {
      this.#unsubLayer?.();
      this.#unsubLayer = undefined;
      this.#returnTarget = null;
      this.#isOpen = false;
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
    this.#sync();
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

  get side(): MkDrawerSide {
    return parseSide(getAttr(this, "side"));
  }
  set side(v: MkDrawerSide) {
    setStrAttr(this, "side", parseSide(v));
  }

  /** Opens the drawer and pushes it onto the top of the Escape / CloseWatcher stack. */
  show(): void {
    this.#setOpen(true, "api");
  }

  /** Closes the drawer and restores focus to the opener. */
  close(reason: MkDrawerCloseReason = "api"): void {
    this.#setOpen(false, reason);
  }

  /** Toggles the drawer open state. */
  toggle(): void {
    this.#setOpen(!this.#isOpen, "api");
  }

  #setOpen(next: boolean, reason: MkDrawerCloseReason, shouldEmit = true): void {
    if (next === this.#isOpen) return;
    this.#isOpen = next;
    setBoolAttr(this, "open", next, false);

    if (next) {
      this.#returnTarget = snapshotReturnTarget();
      this.style.zIndex = String(nextOverlayZIndex());
      this.#sync();
      this.#unsubLayer?.();
      this.#unsubLayer = registerCloseLayer(() => {
        if (!this.#isOpen || !this.dismissOnEscape) return false;
        this.#setOpen(false, "escape");
        return true;
      });
      try {
        this.#panel.focus({ preventScroll: true });
      } catch {}
    } else {
      this.#unsubLayer?.();
      this.#unsubLayer = undefined;
      const target = this.#returnTarget;
      this.#returnTarget = null;
      restoreReturnTarget(target);
    }

    if (shouldEmit) {
      emit<MkDrawerOpenChangeDetail>(this, "mk-open-change", { open: next, reason });
    }
  }

  #sync(): void {
    const side = this.side;
    putAttr(this.#panel, "data-side", side);
    putAttr(this.#panel, "aria-modal", this.modal ? "true" : "false");
    putAttr(this.#panel, "aria-label", this.label || kitLabels.close());
    putAttr(this.#closeBtn, "aria-label", kitLabels.close());
    this.#backdrop.hidden = !this.modal;
    const sz = this.size.trim();
    if (sz) this.#panel.style.setProperty("--_sz", sz);
    else this.#panel.style.removeProperty("--_sz");
  }
}

defineAttrProps(MkDrawerElementImpl.prototype, [
  ["size", "s", "size"],
  ["label", "s", "label"],
  ["dismissOnBackdrop", "b", "dismiss-on-backdrop", true],
  ["dismissOnEscape", "b", "dismiss-on-escape", true],
  ["modal", "b", "modal", true],
]);
