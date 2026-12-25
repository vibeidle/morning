/** Returns window.morning when running inside a Morning host view bridge, or undefined otherwise. */
export function getMorningBridge(): MorningViewBridge | undefined {
  return typeof window !== "undefined" ? (window as { morning?: MorningViewBridge }).morning : undefined;
}

/** Dispatches a bubbling, composed CustomEvent on an element and returns the event instance. */
export function emit<T>(el: EventTarget, type: string, detail: T, cancelable = false): CustomEvent<T> {
  const ev = new CustomEvent<T>(type, { detail, bubbles: true, composed: true, cancelable });
  el.dispatchEvent(ev);
  return ev;
}

/** Reads an attribute value from an element. */
export function getAttr(el: Element, name: string): string | null {
  return el.getAttribute(name);
}

/** Sets an attribute when value is a non-null string, or removes it when null/undefined. */
export function putAttr(el: Element, name: string, value: string | null | undefined): void {
  if (value === null || value === undefined) {
    el.removeAttribute(name);
  } else if (el.getAttribute(name) !== value) {
    el.setAttribute(name, value);
  }
}

/** Attaches an event listener and returns a disposer callback that removes it. */
export function on<K extends keyof HTMLElementEventMap>(
  target: EventTarget,
  type: K | string,
  fn: EventListenerOrEventListenerObject,
  opts?: boolean | AddEventListenerOptions,
): () => void {
  target.addEventListener(type, fn, opts);
  return () => target.removeEventListener(type, fn, opts);
}

/** Returns an element's layout bounding client rect. */
export function rect(el: Element): DOMRect {
  return el.getBoundingClientRect();
}

/** Sets or removes a string attribute only when changed. */
export function setStrAttr(el: Element, name: string, value: unknown): void {
  const next = typeof value === "string" ? value : "";
  putAttr(el, name, next || null);
}

/** Coerces a number or numeric string to a finite positive (or non-negative) number. */
export function coerceNum(value: unknown, allowZero = false): number | undefined {
  const n = typeof value === "number" ? value : typeof value === "string" && value.trim() ? Number(value.trim()) : Number.NaN;
  return Number.isFinite(n) && (allowZero ? n >= 0 : n > 0) ? n : undefined;
}

/** Sets or removes a numeric attribute after coercing finite numeric input. */
export function setNumAttr(el: Element, name: string, value: unknown, allowZero = false): void {
  const n = coerceNum(value, allowZero);
  putAttr(el, name, n !== undefined ? String(n) : null);
}

/** Reads a boolean attribute supporting both default-false presence attributes and default-true "false" overrides. */
export function parseBoolAttr(el: Element, name: string, defaultValue: boolean): boolean {
  const raw = el.getAttribute(name);
  return raw === null ? defaultValue : raw.trim().toLowerCase() !== "false";
}

/** Writes a boolean attribute cleanly for either default-false or default-true semantics. */
export function setBoolAttr(el: Element, name: string, value: boolean, defaultValue: boolean): void {
  const next = Boolean(value);
  if (!defaultValue) {
    if (next) el.setAttribute(name, "");
    else el.removeAttribute(name);
    return;
  }
  if (next) {
    if (el.getAttribute(name)?.trim().toLowerCase() === "false") el.removeAttribute(name);
  } else if (el.getAttribute(name) !== "false") {
    el.setAttribute(name, "false");
  }
}

/** Descriptor for declarative prototype attribute-backed property registration. */
export type AttrPropSpec =
  | readonly [prop: string, kind: "s", attr: string, def?: string]
  | readonly [prop: string, kind: "n", attr: string, def: number, allowZero?: boolean]
  | readonly [prop: string, kind: "b", attr: string, def: boolean];

/** Defines standard attribute-backed prototype getter/setter pairs on a Custom Element prototype. */
export function defineAttrProps(proto: object, specs: readonly AttrPropSpec[]): void {
  for (const spec of specs) {
    const [prop, kind, attrName] = spec;
    Object.defineProperty(proto, prop, {
      enumerable: true,
      configurable: true,
      get(this: Element): unknown {
        if (kind === "s") return getAttr(this, attrName) || spec[3] || "";
        if (kind === "n") return coerceNum(getAttr(this, attrName), spec[4]) ?? spec[3];
        return parseBoolAttr(this, attrName, spec[3]);
      },
      set(this: Element, v: unknown): void {
        if (kind === "s") setStrAttr(this, attrName, v);
        else if (kind === "n") setNumAttr(this, attrName, v, spec[4]);
        else setBoolAttr(this, attrName, Boolean(v), spec[3]);
      },
    });
  }
}

/** Creates an HTML element with optional class/part/attributes and appended children. */
export function h<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  attrs?: Readonly<Record<string, string | undefined>>,
  ...children: Array<Node | string | null | undefined>
): HTMLElementTagNameMap[K] {
  const el = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v !== undefined) el.setAttribute(k, v);
    }
  }
  for (const child of children) {
    if (child !== null && child !== undefined) el.append(child);
  }
  return el;
}

interface SharedObserverEntry {
  observer: IntersectionObserver;
  ctor: typeof IntersectionObserver;
  callbacks: WeakMap<Element, () => void>;
}

const observersByMargin = new Map<string, SharedObserverEntry>();

/** Observes an element with a module-level singleton IntersectionObserver for the given rootMargin. */
export function observeOnceVisible(rootMargin: string, target: Element, onVisible: () => void): () => void {
  if (typeof IntersectionObserver !== "function") {
    onVisible();
    return () => {};
  }
  let entry = observersByMargin.get(rootMargin);
  if (!entry || entry.ctor !== IntersectionObserver) {
    entry?.observer.disconnect();
    const callbacks = new WeakMap<Element, () => void>();
    const observer = new IntersectionObserver(
      (records) => {
        for (const rec of records) {
          if (!rec.isIntersecting) continue;
          const cb = callbacks.get(rec.target);
          if (cb) {
            callbacks.delete(rec.target);
            observer.unobserve?.(rec.target);
            cb();
          }
        }
      },
      { rootMargin },
    );
    entry = { observer, ctor: IntersectionObserver, callbacks };
    observersByMargin.set(rootMargin, entry);
  }
  const active = entry;
  active.callbacks.set(target, onVisible);
  active.observer.observe(target);
  return () => {
    active.callbacks.delete(target);
    active.observer.unobserve?.(target);
  };
}
