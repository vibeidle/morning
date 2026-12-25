import { defineAttrProps, getAttr, getMorningBridge, h, on, putAttr, setStrAttr } from "../core/dom";
import { MkElement } from "../core/element";
import { formatExactLocalTime, formatTime, parseKitTime, watchHostLocale } from "../core/time";
import { lazySheet } from "../core/tokens";

const VALID_MODES: ReadonlySet<string> = new Set<MkTimeMode>(["relative", "datetime", "date", "time", "day"]);
const getTimeStyleSheet = lazySheet(
  `:host{display:inline;font-variant-numeric:tabular-nums}:host([hidden]){display:none}time{font-variant-numeric:tabular-nums}`,
);

const activeTicking = new Set<MkTimeElementImpl>();
let sharedTickerId: ReturnType<typeof setInterval> | null = null;
let stopVisListener: (() => void) | undefined;
let wasHidden = false;

function isViewVisible(): boolean {
  if (typeof document !== "undefined" && document.visibilityState === "hidden") return false;
  return (getMorningBridge()?.visibility ?? "visible") === "visible";
}

function tickAllActive(): void {
  for (const el of activeTicking) el.refresh();
}

function syncSharedTicker(): void {
  const hidden = !isViewVisible();
  const resumed = wasHidden && !hidden;
  wasHidden = hidden;

  if (activeTicking.size === 0) {
    wasHidden = false;
    if (sharedTickerId !== null) {
      clearInterval(sharedTickerId);
      sharedTickerId = null;
    }
    stopVisListener?.();
    stopVisListener = undefined;
    return;
  }
  if (!stopVisListener && typeof document !== "undefined") {
    stopVisListener = on(document, "visibilitychange", syncSharedTicker);
  }
  if (hidden) {
    if (sharedTickerId !== null) {
      clearInterval(sharedTickerId);
      sharedTickerId = null;
    }
    return;
  }
  if (resumed) tickAllActive();
  if (sharedTickerId === null) sharedTickerId = setInterval(tickAllActive, 60_000);
}

/** Returns the count of currently ticking <mk-time> elements (for test assertions). */
export function getActiveTimeTickerCount(): number {
  return activeTicking.size;
}

/** Returns whether the shared 60s <mk-time> interval is currently running (for test assertions). */
export function isSharedTimeTickerRunning(): boolean {
  return sharedTickerId !== null;
}

const normalizeMode = (raw: string | null): MkTimeMode => (raw && VALID_MODES.has(raw) ? (raw as MkTimeMode) : "relative");

/** Autonomous Shadow DOM timestamp element with live locale updates and a single shared 60s relative ticker. */
export class MkTimeElementImpl extends MkElement implements MkTimeElement {
  static readonly observedAttributes = ["value", "mode", "seconds", "locale"] as const;

  declare seconds: boolean;

  readonly #time: HTMLTimeElement;
  #value: string | number | undefined;
  #hostLocale: string | undefined;
  #reflectingValue = false;

  constructor() {
    super();
    const root = this.attachKitShadow([getTimeStyleSheet()]);
    this.#time = h("time", { part: "time" });
    root.append(this.#time);
  }

  connectedCallback(): void {
    const attrValue = getAttr(this, "value");
    if (this.#value === undefined && attrValue !== null) this.#value = attrValue;
    let initial = true;
    this.track(
      watchHostLocale((locale) => {
        this.#hostLocale = locale;
        if (!initial) this.refresh();
      }),
    );
    initial = false;
    const bridge = getMorningBridge();
    if (bridge && typeof bridge.onVisibility === "function") {
      this.track(bridge.onVisibility(() => syncSharedTicker()));
    }
    this.#syncTicker();
    this.refresh();
  }

  override disconnectedCallback(): void {
    activeTicking.delete(this);
    super.disconnectedCallback();
    syncSharedTicker();
  }

  attributeChangedCallback(name: string, oldValue: string | null, newValue: string | null): void {
    if (oldValue === newValue) return;
    if (name === "value" && !this.#reflectingValue) this.#value = newValue ?? undefined;
    else if (name === "mode") this.#syncTicker();
    this.refresh();
  }

  get value(): string | number | undefined { return this.#value; }
  set value(next: string | number | undefined) {
    this.#value = next;
    this.#reflectingValue = true;
    try {
      putAttr(this, "value", next === undefined || next === null || next === "" ? null : String(next));
    } finally {
      this.#reflectingValue = false;
    }
    this.refresh();
  }

  get mode(): MkTimeMode { return normalizeMode(getAttr(this, "mode")); }
  set mode(next: MkTimeMode) {
    putAttr(this, "mode", normalizeMode(next));
    this.#syncTicker();
    this.refresh();
  }

  get locale(): string | undefined { return getAttr(this, "locale") || undefined; }
  set locale(next: string | undefined) { setStrAttr(this, "locale", next); }

  /** Re-renders the formatted timestamp text and ISO/local attributes from current state and clock. */
  refresh(): void {
    const date = parseKitTime(this.#value);
    if (!date) {
      this.#time.textContent = "";
      putAttr(this.#time, "datetime", null);
      putAttr(this.#time, "title", null);
      return;
    }
    putAttr(this.#time, "datetime", date.toISOString());
    putAttr(this.#time, "title", formatExactLocalTime(date));
    this.#time.textContent = formatTime(date.getTime(), {
      mode: this.mode,
      seconds: this.seconds,
      locale: this.locale ?? this.#hostLocale,
    });
  }

  #syncTicker(): void {
    const mode = this.mode;
    if (this.isConnected && (mode === "relative" || mode === "day")) activeTicking.add(this);
    else activeTicking.delete(this);
    syncSharedTicker();
  }
}

defineAttrProps(MkTimeElementImpl.prototype, [["seconds", "b", "seconds", false]]);
