import overlayCSS from "../styles/shadow-overlay.css?raw";
import {
  defineAttrProps,
  emit,
  getAttr,
  h,
  on,
  putAttr,
  setBoolAttr,
  setStrAttr,
} from "../core/dom";
import { MkElement } from "../core/element";
import {
  closeManagedOverlay,
  firstAssignedElement,
  openManagedOverlay,
  parseOverlayAlign,
  parseOverlaySide,
  repositionManagedOverlay,
  type ManagedOverlay,
  type OverlayAnchor,
} from "../core/overlay";
import { getTokenStyleSheet, lazySheet } from "../core/tokens";

const getOverlayStyleSheet = lazySheet(overlayCSS);

/** Autonomous Shadow DOM popover keeping slotted content in Light DOM with shared popover="manual" + fallback positioning. */
export class MkPopoverElementImpl extends MkElement implements MkPopoverElement {
  static readonly observedAttributes = [
    "open",
    "side",
    "align",
    "offset",
    "dismiss-on-outside",
    "dismiss-on-escape",
    "return-focus",
    "match-anchor-width",
  ] as const;

  declare offset: number;
  declare dismissOnOutside: boolean;
  declare dismissOnEscape: boolean;
  declare returnFocus: boolean;
  declare matchAnchorWidth: boolean;

  readonly #triggerSlot: HTMLSlotElement;
  readonly #surface: HTMLDivElement;
  readonly #overlay: ManagedOverlay;

  #anchor: MkPopoverAnchor | undefined;
  #isOpen = false;

  constructor() {
    super();
    const shadow = this.attachKitShadow([getTokenStyleSheet(), getOverlayStyleSheet()]);
    this.#triggerSlot = h("slot", { name: "trigger" });
    this.#surface = h("div", { class: "ov pv", part: "surface", hidden: "" }, h("slot"));
    shadow.append(this.#triggerSlot, this.#surface);

    this.#overlay = {
      kind: "popover",
      host: this,
      panel: this.#surface,
      getAnchor: () => this.#resolveAnchor(),
      getPlacement: () => ({
        side: this.side,
        align: this.align,
        offset: this.offset,
        matchAnchorWidth: this.matchAnchorWidth,
      }),
      dismissOnOutside: () => this.dismissOnOutside,
      dismissOnEscape: () => this.dismissOnEscape,
      returnFocus: () => this.returnFocus,
      onDismiss: (reason) => this.#setOpen(false, reason),
    };

    on(this.#triggerSlot, "slotchange", () => this.#syncTriggerAria());
    on(this.#triggerSlot, "click", (e) => {
      if (e.defaultPrevented) return;
      this.#setOpen(!this.#isOpen, "trigger", this.#getTriggerElement());
    });
  }

  connectedCallback(): void {
    this.#syncTriggerAria();
    this.track(() => {
      if (this.#isOpen) {
        this.#isOpen = false;
        closeManagedOverlay(this.#overlay, false);
      }
    });
    if (this.hasAttribute("open") && !this.#isOpen) {
      this.#setOpen(true, "api", this.#getTriggerElement(), false);
    }
  }

  attributeChangedCallback(name: string, oldVal: string | null, newVal: string | null): void {
    if (oldVal === newVal) return;
    if (name === "open") {
      const want = newVal !== null && newVal.trim().toLowerCase() !== "false";
      if (this.isConnected && want !== this.#isOpen) {
        this.#setOpen(want, "api", want ? this.#getTriggerElement() : null);
      }
      return;
    }
    if (this.#isOpen) repositionManagedOverlay(this.#overlay);
  }

  get open(): boolean {
    return this.#isOpen || (this.hasAttribute("open") && getAttr(this, "open")?.trim().toLowerCase() !== "false");
  }
  set open(v: boolean) {
    const next = Boolean(v);
    if (this.isConnected) {
      this.#setOpen(next, "api", next ? this.#getTriggerElement() : null);
    } else {
      setBoolAttr(this, "open", next, false);
    }
  }

  get side(): MkOverlaySide {
    return parseOverlaySide(getAttr(this, "side"), "bottom");
  }
  set side(v: MkOverlaySide) {
    setStrAttr(this, "side", parseOverlaySide(v, "bottom"));
  }

  get align(): MkOverlayAlign {
    return parseOverlayAlign(getAttr(this, "align"), "start");
  }
  set align(v: MkOverlayAlign) {
    setStrAttr(this, "align", parseOverlayAlign(v, "start"));
  }

  get anchor(): MkPopoverAnchor | undefined {
    return this.#anchor;
  }
  set anchor(v: MkPopoverAnchor | undefined) {
    this.#anchor = v;
    if (this.#isOpen) repositionManagedOverlay(this.#overlay);
  }

  /** Opens the popover programmatically. */
  show(): void {
    this.#setOpen(true, "api", this.#getTriggerElement());
  }

  /** Hides the popover programmatically. */
  hide(): void {
    this.#setOpen(false, "api");
  }

  /** Toggles the popover programmatically. */
  toggle(): void {
    this.#setOpen(!this.#isOpen, "api", this.#getTriggerElement());
  }

  /** Recomputes popover fixed placement immediately when open. */
  reposition(): void {
    repositionManagedOverlay(this.#overlay);
  }

  #getTriggerElement(): HTMLElement | null {
    return firstAssignedElement(this.#triggerSlot);
  }

  #resolveAnchor(): OverlayAnchor | null {
    if (this.#anchor) return this.#anchor;
    return this.#getTriggerElement() ?? this;
  }

  #syncTriggerAria(): void {
    const trigger = this.#getTriggerElement();
    if (!trigger) return;
    putAttr(trigger, "aria-expanded", this.#isOpen ? "true" : "false");
  }

  #setOpen(next: boolean, reason: MkPopoverOpenReason, explicitTrigger?: Element | null, shouldEmit = true): void {
    if (next === this.#isOpen) {
      if (next) repositionManagedOverlay(this.#overlay);
      return;
    }
    this.#isOpen = next;
    setBoolAttr(this, "open", next, false);
    this.#syncTriggerAria();

    if (next) {
      openManagedOverlay(this.#overlay, explicitTrigger);
    } else {
      closeManagedOverlay(this.#overlay, reason !== "outside");
    }
    if (shouldEmit) emit<MkPopoverOpenChangeDetail>(this, "mk-open-change", { open: next, reason });
  }
}

defineAttrProps(MkPopoverElementImpl.prototype, [
  ["offset", "n", "offset", 6, true],
  ["dismissOnOutside", "b", "dismiss-on-outside", true],
  ["dismissOnEscape", "b", "dismiss-on-escape", true],
  ["returnFocus", "b", "return-focus", true],
  ["matchAnchorWidth", "b", "match-anchor-width", false],
]);
