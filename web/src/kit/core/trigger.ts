import { getAttr, on } from "./dom";

const FOCUSABLE_SELECTOR =
  "a[href],area[href],button:not([disabled]),input:not([disabled]):not([type='hidden']),select:not([disabled]),textarea:not([disabled]),summary,[tabindex]:not([tabindex='-1']),[contenteditable]:not([contenteditable='false'])";

let trackedTriggerRef: WeakRef<HTMLElement> | null = null;
let trackerInstalled = false;

function isFocusable(el: Element): el is HTMLElement {
  if (!(el instanceof HTMLElement) || el.hasAttribute("disabled") || getAttr(el, "aria-disabled") === "true") {
    return false;
  }
  try {
    if (el.matches(FOCUSABLE_SELECTOR)) return true;
  } catch {
    return false;
  }
  return Boolean(el.shadowRoot?.delegatesFocus);
}

function findFocusableAncestor(event: Event): HTMLElement | null {
  if (typeof event.composedPath === "function") {
    for (const entry of event.composedPath()) {
      if (entry instanceof Element && isFocusable(entry)) return entry;
    }
  }
  let node: Node | null = event.target instanceof Node ? event.target : null;
  while (node) {
    if (node instanceof Element && isFocusable(node)) return node;
    const root = node.parentElement ? null : node.getRootNode();
    node = node.parentElement ?? (root instanceof ShadowRoot ? root.host : null);
  }
  return null;
}

function recordInteraction(event: Event): void {
  const focusable = findFocusableAncestor(event);
  if (focusable) trackedTriggerRef = new WeakRef(focusable);
}

/** Installs the singleton document capture-phase listener that records the latest focusable interaction target. */
export function initTriggerTracker(): void {
  if (trackerInstalled || typeof document === "undefined") return;
  trackerInstalled = true;
  on(document, "pointerdown", recordInteraction, true);
  on(document, "keydown", recordInteraction, true);
}

/** Resets tracked trigger state (used by unit tests). */
export function resetTrackedTrigger(): void {
  trackedTriggerRef = null;
}

/** Snapshots the focus return target by priority: explicitTrigger > tracked > non-BODY document.activeElement. */
export function snapshotReturnTarget(explicitTrigger?: Element | null): HTMLElement | null {
  if (explicitTrigger instanceof HTMLElement && explicitTrigger.isConnected) return explicitTrigger;
  const tracked = trackedTriggerRef?.deref();
  if (tracked?.isConnected) return tracked;
  const active = typeof document !== "undefined" ? document.activeElement : null;
  if (active instanceof HTMLElement && active.tagName !== "BODY" && active.tagName !== "HTML" && active.isConnected) {
    return active;
  }
  return null;
}

/** Restores focus to a snapshotted trigger without scrolling the viewport. */
export function restoreReturnTarget(target: HTMLElement | null | undefined): void {
  if (!target?.isConnected) return;
  try {
    target.focus({ preventScroll: true });
  } catch {
    try {
      target.focus();
    } catch {}
  }
}
