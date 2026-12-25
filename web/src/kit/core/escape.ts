import { on } from "./dom";

/** EscapeHandler returns true when it consumed the Escape key press. */
export type EscapeHandler = (event: KeyboardEvent) => boolean;

interface CloseWatcherLike {
  onclose: ((event: Event) => void) | null;
  oncancel: ((event: Event) => void) | null;
  destroy?: () => void;
  close?: () => void;
}

type CloseWatcherCtor = new () => CloseWatcherLike;

const handlers: EscapeHandler[] = [];
let escapeListenerInstalled = false;
let suppressCloseWatcherUntil = 0;
let overlayZSeq = 60;

/** Allocates the next monotonic z-index shared across layered kit surfaces (<mk-drawer>, <mk-lightbox>). */
export function nextOverlayZIndex(): number {
  return ++overlayZSeq;
}

function handleDocumentEscape(event: KeyboardEvent): void {
  if (event.key !== "Escape" || event.defaultPrevented) return;
  for (let i = handlers.length - 1; i >= 0; i -= 1) {
    if (handlers[i](event)) {
      suppressCloseWatcherUntil = Date.now() + 50;
      event.preventDefault();
      event.stopPropagation();
      event.stopImmediatePropagation();
      return;
    }
  }
}

/** Installs the singleton document capture-phase Escape arbitration listener. */
export function initEscapeArbitration(): void {
  if (escapeListenerInstalled || typeof document === "undefined") return;
  escapeListenerInstalled = true;
  on(document, "keydown", handleDocumentEscape as EventListener, true);
}

/** Registers a top-of-stack capture-phase Escape handler and returns its disposer. */
export function registerEscapeHandler(handler: EscapeHandler): () => void {
  initEscapeArbitration();
  handlers.push(handler);
  return () => {
    const idx = handlers.lastIndexOf(handler);
    if (idx >= 0) handlers.splice(idx, 1);
  };
}

/**
 * Registers a layered dismissible surface (drawer, lightbox, overlay) onto the shared LIFO Escape
 * and CloseWatcher stack so Escape always closes only the topmost layer.
 */
export function registerCloseLayer(onClose: () => boolean): () => void {
  let active = true;
  const handler: EscapeHandler = () => {
    if (!active) return false;
    return onClose();
  };
  const unregisterEscape = registerEscapeHandler(handler);

  let watcher: CloseWatcherLike | null = null;
  const WatcherCtor =
    typeof window !== "undefined"
      ? (window as unknown as { CloseWatcher?: CloseWatcherCtor }).CloseWatcher
      : undefined;
  if (typeof WatcherCtor === "function") {
    try {
      watcher = new WatcherCtor();
      watcher.onclose = () => {
        if (!active || Date.now() < suppressCloseWatcherUntil) return;
        const top = handlers[handlers.length - 1];
        if (top === handler) {
          onClose();
        }
      };
    } catch {
      watcher = null;
    }
  }

  return () => {
    if (!active) return;
    active = false;
    unregisterEscape();
    try {
      watcher?.destroy?.();
    } catch {}
    watcher = null;
  };
}

/** Returns true when any native modal <dialog> is open in Light DOM, kit overlay hosts, or any reachable open Shadow Root. */
export function hasOpenModalDialog(): boolean {
  if (typeof document === "undefined") return false;
  const stack: Array<Document | ShadowRoot> = [document];
  while (stack.length > 0) {
    const root = stack.pop()!;
    try {
      if (root.querySelector("dialog:modal") !== null) return true;
    } catch {}
    for (const dlg of root.querySelectorAll("dialog[open]")) {
      try {
        if (dlg.matches(":modal")) return true;
      } catch {}
      if (root instanceof ShadowRoot && root.host.hasAttribute("data-mk-overlay-host")) return true;
    }
    for (const el of root.querySelectorAll("*")) {
      if (el.shadowRoot) stack.push(el.shadowRoot);
    }
  }
  return false;
}
