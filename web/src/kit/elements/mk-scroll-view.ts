import { defineAttrProps, emit, getAttr, on, putAttr, rect, setStrAttr } from "../core/dom";

const SCROLL_KEYS = new Set(["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"]);
const START_KEYS = new Set(["ArrowUp", "PageUp", "Home"]);
const SMOOTH_SCROLL_IDLE_MS = 600;
const normAnchor = (raw: string | null): MkScrollAnchor => (raw === "bottom" ? "bottom" : "top");

function containsKeyedNode(nodes: NodeList): boolean {
  for (const node of nodes) {
    if (node instanceof Element && (node.matches("[data-mk-key]") || node.querySelector("[data-mk-key]") !== null)) {
      return true;
    }
  }
  return false;
}

interface SavedAnchor {
  key: string;
  el: HTMLElement;
  topOffset: number;
}

/** Autonomous Light DOM anchor-preserving scroll container that never mutates author children. */
export class MkScrollViewElementImpl extends HTMLElement implements MkScrollViewElement {
  static readonly observedAttributes = ["anchor", "preload-margin", "stick-threshold", "at-end", "highlight-duration"] as const;

  declare preloadMargin: number;
  declare stickThreshold: number;
  declare atEnd: boolean;
  declare highlightDuration: number;

  #stuckToEnd = false;
  #detached = false;
  #anchor: SavedAnchor | null = null;
  #atStartEdge = false;
  #atEndEdge = false;
  #progTop: number | null = null;
  #progSmooth = false;
  #smoothTimer: ReturnType<typeof setTimeout> | undefined;
  #browsed = false;
  #touchY = 0;

  #mo: MutationObserver | undefined;
  #ro: ResizeObserver | undefined;
  readonly #observed = new Set<Element>();
  #cleanups: Array<() => void> = [];
  #hlEl: Element | null = null;
  #hlTimer: ReturnType<typeof setTimeout> | undefined;

  connectedCallback(): void {
    const bottom = this.anchor === "bottom";
    this.#stuckToEnd = bottom && this.atEnd;
    this.#detached = bottom && !this.atEnd;
    this.#browsed = this.#atStartEdge = this.#atEndEdge = false;

    const p: AddEventListenerOptions = { passive: true };
    this.#cleanups = [
      on(this, "scroll", this.#onScroll, p),
      on(this, "scrollend", this.#onScrollEnd, p),
      on(this, "wheel", this.#onWheel as EventListener, p),
      on(this, "touchstart", this.#onTouchStart as EventListener, p),
      on(this, "touchmove", this.#onTouchMove as EventListener, p),
      on(this, "pointerdown", this.#onPointerDown, p),
      on(this, "keydown", this.#onKeyDown as EventListener),
    ];

    if (typeof ResizeObserver === "function") {
      this.#ro = new ResizeObserver(() => {
        if (this.isConnected) this.#holdPosition();
      });
      this.#ro.observe(this);
    }
    if (typeof MutationObserver === "function") {
      this.#mo = new MutationObserver((records) => {
        if (!this.isConnected) return;
        if (records.length > 0 && records.every((rec) => this.#isRowInternalMutation(rec))) return;
        this.#syncRows();
        this.#holdPosition();
        const m = this.preloadMargin;
        if (this.scrollTop > m) this.#atStartEdge = false;
        if (this.#distEnd() > m) this.#atEndEdge = false;
      });
      this.#mo.observe(this, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-mk-key"] });
    }
    queueMicrotask(() => {
      if (!this.isConnected) return;
      this.#syncRows();
      if (this.anchor === "bottom" && this.atEnd && this.#stuckToEnd) this.#holdPosition();
      else this.#recordAnchor();
    });
  }

  disconnectedCallback(): void {
    for (const fn of this.#cleanups) fn();
    this.#cleanups = [];
    this.#mo?.disconnect();
    this.#mo = undefined;
    this.#ro?.disconnect();
    this.#ro = undefined;
    this.#observed.clear();
    this.#anchor = null;
    this.#clearSmoothProg();
    this.#progTop = null;
    this.#clearHighlight();
  }

  attributeChangedCallback(name: string, oldVal: string | null, newVal: string | null): void {
    if (oldVal === newVal || !this.isConnected) return;
    if (name === "at-end" || name === "anchor" || name === "stick-threshold") {
      this.#evalStick(this.#distEnd());
      if (!this.#stuckToEnd && !this.#anchor) this.#recordAnchor();
    }
  }

  get anchor(): MkScrollAnchor { return normAnchor(getAttr(this, "anchor")); }
  set anchor(v: MkScrollAnchor) { setStrAttr(this, "anchor", normAnchor(v)); }

  get stuckToEnd(): boolean { return this.#stuckToEnd; }
  get detached(): boolean { return this.#detached; }

  /** Finds a descendant [data-mk-key] row safely without CSS selector injection, scrolls it into view, and optionally highlights it. */
  scrollToKey(key: string, opts?: MkScrollToKeyOptions): boolean {
    if (typeof key !== "string" || !key) return false;
    const row = this.#findRow(key);
    if (!row) return false;

    const rr = rect(row);
    const rowTop = this.scrollTop + (rr.top - rect(this).top);
    const align = opts?.align ?? "center";
    const offset = align === "start" ? 0 : align === "end" ? Math.max(0, this.clientHeight - rr.height) : Math.max(0, (this.clientHeight - rr.height) / 2);
    const raw = Math.max(0, rowTop - offset);
    const maxTop = Math.max(0, this.scrollHeight - this.clientHeight);
    const target = maxTop > 0 ? Math.min(raw, maxTop) : raw;

    this.#evalStick(Math.max(0, this.scrollHeight - target - this.clientHeight));
    if (opts?.behavior === "smooth" && typeof this.scrollTo === "function") {
      if (Math.abs(this.scrollTop - target) >= 1) {
        this.#progTop = target;
        this.#progSmooth = true;
        this.#armSmoothTimer();
      } else {
        this.#clearSmoothProg();
        this.#progTop = null;
      }
      this.scrollTo({ top: target, behavior: "smooth" });
    } else {
      this.#setTop(target);
    }
    this.#anchor = { key, el: row, topOffset: rowTop - target };
    if (opts?.highlight) this.#applyHighlight(row);
    return true;
  }

  /** Scrolls to the top of the scroll container and detaches bottom-stick when active. */
  scrollToStart(): void {
    if (this.anchor === "bottom") {
      this.#setStick(false, !this.atEnd || Math.max(0, this.scrollHeight - this.clientHeight) > Math.max(this.clientHeight, this.stickThreshold));
    }
    this.#setTop(0);
    this.#recordAnchor();
  }

  /** Scrolls to the bottom of the scroll container and optionally resumes bottom-stick tracking. */
  scrollToEnd(opts?: MkScrollToEndOptions): void {
    const target = Math.max(0, this.scrollHeight - this.clientHeight);
    const stick = this.anchor === "bottom" && this.atEnd && (opts?.stick ?? true);
    this.#setStick(stick, this.anchor === "bottom" && !this.atEnd);
    if (stick) this.#anchor = null;
    this.#setTop(this.scrollHeight > 0 ? target : 0);
    if (!stick) this.#recordAnchor();
  }

  #findRow(key: string): HTMLElement | null {
    for (const el of this.querySelectorAll<HTMLElement>("[data-mk-key]")) {
      if (getAttr(el, "data-mk-key") === key) return el;
    }
    return null;
  }

  #syncRows(): void {
    if (!this.#ro) return;
    const cur = new Set<Element>(this.querySelectorAll("[data-mk-key]"));
    for (const el of this.#observed) {
      if (!cur.has(el)) {
        this.#ro.unobserve(el);
        this.#observed.delete(el);
      }
    }
    for (const el of cur) {
      if (!this.#observed.has(el)) {
        this.#ro.observe(el);
        this.#observed.add(el);
      }
    }
  }

  #recordAnchor(): void {
    const rows = this.querySelectorAll<HTMLElement>("[data-mk-key]");
    if (!rows.length) {
      this.#anchor = null;
      return;
    }
    const vpTop = rect(this).top;
    let lo = 0;
    let hi = rows.length - 1;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (rect(rows[mid]).bottom > vpTop) hi = mid;
      else lo = mid + 1;
    }
    const row = rows[lo];
    const key = getAttr(row, "data-mk-key");
    this.#anchor = key !== null ? { key, el: row, topOffset: rect(row).top - vpTop } : null;
  }

  #setTop(value: number): void {
    this.#clearSmoothProg();
    const maxTop = Math.max(0, this.scrollHeight - this.clientHeight);
    const clamped = Math.max(0, this.scrollHeight > 0 && this.clientHeight > 0 ? Math.min(value, maxTop) : value);
    if (Math.abs(this.scrollTop - clamped) < 0.5) return;
    this.#progTop = clamped;
    this.scrollTop = clamped;
    const m = this.preloadMargin;
    if (this.scrollTop > m) this.#atStartEdge = false;
    if (this.#distEnd() > m) this.#atEndEdge = false;
  }

  #isRowInternalMutation(record: MutationRecord): boolean {
    if (record.type === "attributes") return false;
    const target = record.target;
    if (!(target instanceof Element) || target === this) return false;
    const row = target.closest("[data-mk-key]");
    if (!row || row === this || !this.contains(row)) return false;
    if (containsKeyedNode(record.addedNodes) || containsKeyedNode(record.removedNodes)) return false;
    return true;
  }

  #armSmoothTimer(): void {
    if (this.#smoothTimer !== undefined) clearTimeout(this.#smoothTimer);
    this.#smoothTimer = setTimeout(() => {
      this.#smoothTimer = undefined;
      this.#progSmooth = false;
      this.#progTop = null;
    }, SMOOTH_SCROLL_IDLE_MS);
  }

  #clearSmoothProg(): void {
    this.#progSmooth = false;
    if (this.#smoothTimer !== undefined) {
      clearTimeout(this.#smoothTimer);
      this.#smoothTimer = undefined;
    }
  }

  #interruptSmoothProg(): void {
    if (!this.#progSmooth) return;
    this.#clearSmoothProg();
    this.#progTop = null;
  }

  #holdPosition(): void {
    if (this.anchor === "bottom" && this.atEnd && this.#stuckToEnd) {
      this.#setTop(this.scrollHeight > 0 ? Math.max(0, this.scrollHeight - this.clientHeight) : 0);
      return;
    }
    const a = this.#anchor;
    if (!a) {
      this.#recordAnchor();
      return;
    }
    const row = a.el.isConnected && this.contains(a.el) && getAttr(a.el, "data-mk-key") === a.key ? a.el : this.#findRow(a.key);
    if (!row) {
      this.#anchor = null;
      this.#recordAnchor();
      return;
    }
    a.el = row;
    const delta = rect(row).top - rect(this).top - a.topOffset;
    if (Math.abs(delta) >= 1) {
      this.#setTop(this.scrollTop + delta);
      this.#recordAnchor();
    }
  }

  #distEnd(): number { return Math.max(0, this.scrollHeight - this.scrollTop - this.clientHeight); }

  #setStick(stuck: boolean, detached: boolean): void {
    if (stuck === this.#stuckToEnd && detached === this.#detached) return;
    this.#stuckToEnd = stuck;
    this.#detached = detached;
    emit<MkStickChangeDetail>(this, "mk-stick-change", { stuckToEnd: stuck, detached });
  }

  #evalStick(dist: number): void {
    if (this.anchor !== "bottom") {
      this.#setStick(false, false);
      return;
    }
    const th = this.stickThreshold;
    this.#setStick(this.atEnd && dist <= th, !this.atEnd || dist > Math.max(this.clientHeight, th));
  }

  #checkEdges(intent?: "start" | "end"): void {
    const m = this.preloadMargin;
    const dist = this.#distEnd();
    const suppressStart =
      this.anchor === "bottom" && this.#stuckToEnd && (!this.#browsed || (this.scrollHeight > this.clientHeight && this.scrollTop > m));

    if (!suppressStart && this.scrollTop <= m) {
      if (!this.#atStartEdge && intent !== "end") {
        this.#atStartEdge = true;
        emit<MkReachStartDetail>(this, "mk-reach-start", { scrollTop: this.scrollTop });
      }
    } else if (this.scrollTop > m) {
      this.#atStartEdge = false;
    }

    if (dist <= m) {
      if (!this.#atEndEdge && intent !== "start") {
        this.#atEndEdge = true;
        emit<MkReachEndDetail>(this, "mk-reach-end", { distanceFromEnd: dist });
      }
    } else {
      this.#atEndEdge = false;
    }
  }

  #applyHighlight(row: HTMLElement): void {
    this.#clearHighlight();
    const dur = this.highlightDuration;
    if (dur <= 0) return;
    putAttr(row, "data-mk-highlight", "1");
    this.#hlEl = row;
    this.#hlTimer = setTimeout(() => this.#clearHighlight(), dur);
  }

  #clearHighlight(): void {
    if (this.#hlTimer !== undefined) {
      clearTimeout(this.#hlTimer);
      this.#hlTimer = undefined;
    }
    if (this.#hlEl) putAttr(this.#hlEl, "data-mk-highlight", null);
    this.#hlEl = null;
  }

  readonly #onScroll = (): void => {
    if (this.#progTop !== null) {
      if (Math.abs(this.scrollTop - this.#progTop) < 1) {
        this.#clearSmoothProg();
        this.#progTop = null;
        return;
      }
      if (this.#progSmooth) {
        this.#armSmoothTimer();
        return;
      }
    }
    this.#clearSmoothProg();
    this.#progTop = null;
    this.#browsed = true;
    this.#evalStick(this.#distEnd());
    this.#recordAnchor();
    this.#checkEdges();
  };

  readonly #onScrollEnd = (): void => {
    if (!this.#progSmooth) return;
    this.#clearSmoothProg();
    this.#progTop = null;
  };

  readonly #onPointerDown = (): void => {
    this.#interruptSmoothProg();
  };

  readonly #onWheel = (e: WheelEvent): void => {
    this.#interruptSmoothProg();
    this.#browsed = true;
    if (e.deltaY < 0) this.#checkEdges("start");
    else if (e.deltaY > 0) this.#checkEdges("end");
  };

  readonly #onTouchStart = (e: TouchEvent): void => {
    if (e.touches[0]) this.#touchY = e.touches[0].clientY;
  };

  readonly #onTouchMove = (e: TouchEvent): void => {
    if (!e.touches[0]) return;
    this.#interruptSmoothProg();
    this.#browsed = true;
    const d = e.touches[0].clientY - this.#touchY;
    if (d > 0) this.#checkEdges("start");
    else if (d < 0) this.#checkEdges("end");
  };

  readonly #onKeyDown = (e: KeyboardEvent): void => {
    if (!SCROLL_KEYS.has(e.key)) return;
    this.#interruptSmoothProg();
    this.#browsed = true;
    this.#checkEdges(START_KEYS.has(e.key) ? "start" : "end");
  };
}

defineAttrProps(MkScrollViewElementImpl.prototype, [
  ["preloadMargin", "n", "preload-margin", 800, true],
  ["stickThreshold", "n", "stick-threshold", 80, true],
  ["atEnd", "b", "at-end", true],
  ["highlightDuration", "n", "highlight-duration", 1800, true],
]);
