import kitMenuCSS from "../styles/kit-menu.css?raw";
import overlayCSS from "../styles/shadow-overlay.css?raw";
import {
  coerceNum,
  defineAttrProps,
  emit,
  getAttr,
  getMorningBridge,
  h,
  on,
  putAttr,
  setBoolAttr,
  setNumAttr,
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

const getMenuStyleSheet = lazySheet(kitMenuCSS);
const getOverlayStyleSheet = lazySheet(overlayCSS);

type MenuActionItem = Extract<MkMenuItem, { id: string }>;

/** Autonomous Shadow DOM menu sharing popover="manual" positioning, single-source menu styles, and live host action invocation. */
export class MkMenuElementImpl extends MkElement implements MkMenuElement {
  static readonly observedAttributes = ["open", "side", "align", "offset", "action-placement", "context-revision"] as const;

  declare offset: number;
  declare actionPlacement: string;

  readonly #triggerSlot: HTMLSlotElement;
  readonly #surface: HTMLDivElement;
  readonly #overlay: ManagedOverlay;

  #items: readonly MkMenuItem[] | undefined;
  #actionPayload: MkMenuActionPayload | undefined;
  #hostActions: MorningContextAction[] = [];
  #virtualAnchor: MkPopoverAnchorRect | null = null;
  #isOpen = false;
  #openGen = 0;
  #explicitContextRevision: number | undefined;
  #openedContextRevision: number | undefined;
  #unsubCtx: (() => void) | undefined;

  constructor() {
    super();
    const shadow = this.attachKitShadow([getTokenStyleSheet(), getMenuStyleSheet(), getOverlayStyleSheet()]);
    this.#triggerSlot = h("slot", { name: "trigger" });
    this.#surface = h("div", { class: "ov mk-menu", part: "surface", role: "menu", hidden: "" });
    shadow.append(this.#triggerSlot, this.#surface);

    this.#overlay = {
      kind: "menu",
      host: this,
      panel: this.#surface,
      getAnchor: () => this.#resolveAnchor(),
      getPlacement: () => ({ side: this.side, align: this.align, offset: this.offset }),
      dismissOnOutside: () => true,
      dismissOnEscape: () => true,
      returnFocus: () => true,
      onDismiss: (reason) => this.#setOpen(false, reason === "escape"),
    };

    on(this.#triggerSlot, "slotchange", () => this.#syncTriggerAria());
    on(this.#triggerSlot, "click", (e) => {
      if (e.defaultPrevented) return;
      if (this.#isOpen) {
        this.#setOpen(false, false);
      } else {
        this.#virtualAnchor = null;
        this.#setOpen(true, false, this.#getTriggerElement());
      }
    });
    on(this.#surface, "keydown", ((e: KeyboardEvent) => this.#onMenuKeyDown(e)) as EventListener);
  }

  connectedCallback(): void {
    this.#bindHostActions();
    this.#syncTriggerAria();
    this.#renderItems();
    this.track(() => {
      this.#unsubCtx?.();
      this.#unsubCtx = undefined;
      if (this.#isOpen) {
        this.#isOpen = false;
        closeManagedOverlay(this.#overlay, false);
      }
    });
    if (this.hasAttribute("open") && !this.#isOpen) {
      this.#setOpen(true, false, this.#getTriggerElement(), false);
    }
  }

  attributeChangedCallback(name: string, oldVal: string | null, newVal: string | null): void {
    if (oldVal === newVal) return;
    if (name === "open") {
      const want = newVal !== null && newVal.trim().toLowerCase() !== "false";
      if (this.isConnected && want !== this.#isOpen) {
        this.#setOpen(want, false, want ? this.#getTriggerElement() : null);
      }
      return;
    }
    if (name === "action-placement") {
      this.#bindHostActions();
      this.#renderItems();
    }
    if (name === "context-revision") {
      const next = coerceNum(newVal, true);
      this.#explicitContextRevision = next;
      if (this.#isOpen && this.#openedContextRevision !== undefined && next !== undefined && next !== this.#openedContextRevision) {
        this.#setOpen(false, false);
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
      if (next) this.#virtualAnchor = null;
      this.#setOpen(next, false, next ? this.#getTriggerElement() : null);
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
    return parseOverlayAlign(getAttr(this, "align"), "end");
  }
  set align(v: MkOverlayAlign) {
    setStrAttr(this, "align", parseOverlayAlign(v, "end"));
  }

  get items(): readonly MkMenuItem[] | undefined {
    return this.#items;
  }
  set items(v: readonly MkMenuItem[] | undefined) {
    this.#items = Array.isArray(v) ? v : undefined;
    this.#renderItems();
    if (this.#isOpen) repositionManagedOverlay(this.#overlay);
  }

  get actionPayload(): MkMenuActionPayload | undefined {
    return this.#actionPayload;
  }
  set actionPayload(v: MkMenuActionPayload | undefined) {
    this.#actionPayload = v && typeof v === "object" ? { ...v } : undefined;
  }

  get contextRevision(): number | undefined {
    if (this.#explicitContextRevision !== undefined) return this.#explicitContextRevision;
    return getMorningBridge()?.context?.contextRevision;
  }
  set contextRevision(v: number | undefined) {
    const next = coerceNum(v, true);
    this.#explicitContextRevision = next;
    setNumAttr(this, "context-revision", next, true);
    if (this.#isOpen && this.#openedContextRevision !== undefined && next !== undefined && next !== this.#openedContextRevision) {
      this.#setOpen(false, false);
    }
  }

  /** Opens the menu anchored to its trigger slot. */
  show(): void {
    this.#virtualAnchor = null;
    this.#setOpen(true, false, this.#getTriggerElement());
  }

  /** Opens the menu anchored at the given viewport coordinates. */
  openAt(clientX: number, clientY: number): void {
    this.#virtualAnchor = { x: Number(clientX) || 0, y: Number(clientY) || 0, width: 0, height: 0 };
    this.#setOpen(true, false, null);
  }

  /** Closes the menu and restores focus to the trigger. */
  close(): void {
    this.#setOpen(false, true);
  }

  #getTriggerElement(): HTMLElement | null {
    return firstAssignedElement(this.#triggerSlot);
  }

  #resolveAnchor(): OverlayAnchor | null {
    if (this.#virtualAnchor) return this.#virtualAnchor;
    return this.#getTriggerElement() ?? this;
  }

  #syncTriggerAria(): void {
    const trigger = this.#getTriggerElement();
    if (!trigger) return;
    putAttr(trigger, "aria-haspopup", "menu");
    putAttr(trigger, "aria-expanded", this.#isOpen ? "true" : "false");
  }

  #currentContextRevision(): number | undefined {
    if (this.#explicitContextRevision !== undefined) return this.#explicitContextRevision;
    return getMorningBridge()?.context?.contextRevision;
  }

  #isContextStale(): boolean {
    if (this.#openedContextRevision === undefined) return false;
    const current = this.#currentContextRevision();
    return current !== undefined && current !== this.#openedContextRevision;
  }

  #bindHostActions(): void {
    this.#unsubCtx?.();
    this.#unsubCtx = undefined;
    this.#hostActions = [];
    const bridge = getMorningBridge();
    if (!bridge || typeof bridge.onContext !== "function") return;
    this.#unsubCtx = bridge.onContext((ctx) => {
      if (
        this.#isOpen &&
        this.#explicitContextRevision === undefined &&
        this.#openedContextRevision !== undefined &&
        typeof ctx?.contextRevision === "number" &&
        ctx.contextRevision !== this.#openedContextRevision
      ) {
        this.#setOpen(false, false);
      }
      const placement = this.actionPlacement;
      if (!placement) return;
      const next = Array.isArray(ctx?.actions) ? ctx.actions.filter((a) => a.placement === placement) : [];
      this.#hostActions = next;
      this.#renderItems();
      if (this.#isOpen) repositionManagedOverlay(this.#overlay);
    });
  }

  #setOpen(next: boolean, restoreFocus: boolean, explicitTrigger?: Element | null, shouldEmit = true): void {
    if (next === this.#isOpen) {
      if (next) repositionManagedOverlay(this.#overlay);
      return;
    }
    this.#openGen += 1;
    this.#isOpen = next;
    setBoolAttr(this, "open", next, false);
    this.#syncTriggerAria();

    if (next) {
      this.#openedContextRevision = this.#currentContextRevision();
      this.#renderItems();
      openManagedOverlay(this.#overlay, explicitTrigger);
      this.#focusEnabledItem(0);
    } else {
      this.#openedContextRevision = undefined;
      this.#virtualAnchor = null;
      closeManagedOverlay(this.#overlay, restoreFocus);
    }
    if (shouldEmit) emit<MkMenuOpenChangeDetail>(this, "mk-open-change", { open: next });
  }

  #renderItems(): void {
    const nodes: HTMLElement[] = [];
    const customItems = this.#items ?? [];
    for (const entry of customItems) {
      if (entry.type === "separator") {
        nodes.push(h("div", { role: "separator", part: "separator" }));
      } else {
        nodes.push(this.#buildItemButton(entry));
      }
    }
    if (customItems.length > 0 && this.#hostActions.length > 0) {
      nodes.push(h("div", { role: "separator", part: "separator" }));
    }
    for (const action of this.#hostActions) {
      nodes.push(this.#buildActionButton(action));
    }
    this.#surface.replaceChildren(...nodes);
  }

  #createMenuIcon(icon: MorningPluginIcon | undefined): HTMLElement | null {
    if (!icon) return null;
    const el = h("mk-icon", { size: "14" }) as MkIconElement;
    el.icon = icon;
    return el;
  }

  #buildItemButton(item: MenuActionItem): HTMLButtonElement {
    const btn = h(
      "button",
      {
        type: "button",
        role: "menuitem",
        part: "item",
        tabindex: "-1",
        "aria-selected": item.selected ? "true" : undefined,
        "data-danger": item.danger ? "true" : undefined,
      },
      this.#createMenuIcon(item.icon),
      h("span", { class: "lb" }, item.label),
      item.shortcut ? h("span", { class: "sc" }, item.shortcut) : null,
    );
    btn.disabled = Boolean(item.disabled);
    const renderGen = this.#openGen;
    on(btn, "click", () => {
      if (btn.disabled || !this.#isOpen || renderGen !== this.#openGen) return;
      if (this.#explicitContextRevision !== undefined && this.#isContextStale()) {
        this.#setOpen(false, false);
        return;
      }
      const revision = this.#explicitContextRevision ?? getMorningBridge()?.context?.contextRevision;
      emit<MkMenuSelectDetail>(
        this,
        "mk-select",
        { id: item.id, source: "item", item, ...(revision !== undefined ? { contextRevision: revision } : {}) },
        true,
      );
      this.#setOpen(false, true);
    });
    return btn;
  }

  #buildActionButton(action: MorningContextAction): HTMLButtonElement {
    const btn = h(
      "button",
      { type: "button", role: "menuitem", part: "item", tabindex: "-1" },
      this.#createMenuIcon(action.icon),
      h("span", { class: "lb" }, action.title),
    );
    const renderGen = this.#openGen;
    on(btn, "click", () => {
      if (!this.#isOpen || renderGen !== this.#openGen) return;
      if (this.#explicitContextRevision !== undefined && this.#isContextStale()) {
        this.#setOpen(false, false);
        return;
      }
      const revision = this.#explicitContextRevision ?? getMorningBridge()?.context?.contextRevision;
      const ev = emit<MkMenuSelectDetail>(
        this,
        "mk-select",
        { id: action.id, source: "host-action", action, ...(revision !== undefined ? { contextRevision: revision } : {}) },
        true,
      );
      this.#setOpen(false, true);
      if (ev.defaultPrevented) return;
      const bridge = getMorningBridge();
      if (!bridge?.ui?.invokeAction) return;
      const base = this.#actionPayload;
      const payload: MorningInvokeActionPayload = {
        ...(typeof base?.sessionID === "string" ? { sessionID: base.sessionID } : {}),
        ...(typeof base?.messageID === "string" ? { messageID: base.messageID } : {}),
        package: action.package,
        contextRevision: revision,
      };
      void bridge.ui.invokeAction(action.id, payload);
    });
    return btn;
  }

  #enabledButtons(): HTMLButtonElement[] {
    return Array.from(this.#surface.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)'));
  }

  #focusEnabledItem(index: number): void {
    const items = this.#enabledButtons();
    if (items.length === 0) return;
    const clamped = ((index % items.length) + items.length) % items.length;
    for (let i = 0; i < items.length; i += 1) {
      items[i].tabIndex = i === clamped ? 0 : -1;
    }
    try {
      items[clamped].focus({ preventScroll: true });
    } catch {
      items[clamped].focus();
    }
  }

  #onMenuKeyDown(e: KeyboardEvent): void {
    const items = this.#enabledButtons();
    if (items.length === 0) return;
    const active = this.shadowRoot?.activeElement as HTMLButtonElement | null;
    const curIdx = active ? items.indexOf(active) : -1;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      this.#focusEnabledItem(curIdx < 0 ? 0 : curIdx + 1);
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      this.#focusEnabledItem(curIdx < 0 ? items.length - 1 : curIdx - 1);
    } else if (e.key === "Home") {
      e.preventDefault();
      this.#focusEnabledItem(0);
    } else if (e.key === "End") {
      e.preventDefault();
      this.#focusEnabledItem(items.length - 1);
    } else if (e.key === "Enter" || e.key === " ") {
      if (curIdx >= 0) {
        e.preventDefault();
        items[curIdx].click();
      }
    } else if (e.key === "Tab") {
      this.#setOpen(false, false);
    }
  }
}

defineAttrProps(MkMenuElementImpl.prototype, [
  ["offset", "n", "offset", 4, true],
  ["actionPlacement", "s", "action-placement"],
]);
