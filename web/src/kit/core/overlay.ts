import { on, rect } from "./dom";
import { registerEscapeHandler } from "./escape";
import { isForceFallback } from "./flags";
import { initTriggerTracker, restoreReturnTarget, snapshotReturnTarget } from "./trigger";

const VIEWPORT_PAD = 8;
const OVERLAY_SIDES = new Set<MkOverlaySide>(["top", "bottom", "left", "right"]);
const OVERLAY_ALIGNS = new Set<MkOverlayAlign>(["start", "center", "end"]);

/** Normalizes an overlay side attribute/property value with a default fallback. */
export function parseOverlaySide(value: string | null | undefined, fallback: MkOverlaySide = "bottom"): MkOverlaySide {
  return value && OVERLAY_SIDES.has(value as MkOverlaySide) ? (value as MkOverlaySide) : fallback;
}

/** Normalizes an overlay align attribute/property value with a default fallback. */
export function parseOverlayAlign(value: string | null | undefined, fallback: MkOverlayAlign = "start"): MkOverlayAlign {
  return value && OVERLAY_ALIGNS.has(value as MkOverlayAlign) ? (value as MkOverlayAlign) : fallback;
}

/** Returns the first assigned HTMLElement inside a slot, or null. */
export function firstAssignedElement(slot: HTMLSlotElement): HTMLElement | null {
  for (const el of slot.assignedElements({ flatten: true })) {
    if (el instanceof HTMLElement) return el;
  }
  return null;
}

/** Virtual or element anchor accepted by the shared overlay positioning engine. */
export type OverlayAnchor = Element | MkPopoverAnchorRect;

/** Configuration for a managed overlay instance registered with the shared stack. */
export interface ManagedOverlay {
  readonly kind: "menu" | "popover";
  readonly host: HTMLElement;
  readonly panel: HTMLElement;
  readonly getAnchor: () => OverlayAnchor | null;
  readonly getPlacement: () => { side: MkOverlaySide; align: MkOverlayAlign; offset: number; matchAnchorWidth?: boolean };
  readonly dismissOnOutside: () => boolean;
  readonly dismissOnEscape: () => boolean;
  readonly returnFocus: () => boolean;
  readonly onDismiss: (reason: "outside" | "escape") => void;
}

interface ActiveOverlayEntry {
  overlay: ManagedOverlay;
  returnTarget: HTMLElement | null;
}

const openStack: ActiveOverlayEntry[] = [];
let globalCleanups: Array<() => void> = [];
let rafId = 0;

function supportsManualPopover(panel: HTMLElement): boolean {
  return !isForceFallback() && typeof (panel as { showPopover?: () => void }).showPopover === "function";
}

function anchorToRect(anchor: OverlayAnchor): { left: number; top: number; right: number; bottom: number; width: number; height: number } {
  if (anchor instanceof Element) {
    const r = rect(anchor);
    return { left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height };
  }
  const w = Number.isFinite(anchor.width) ? Math.max(0, anchor.width!) : 0;
  const h = Number.isFinite(anchor.height) ? Math.max(0, anchor.height!) : 0;
  return { left: anchor.x, top: anchor.y, right: anchor.x + w, bottom: anchor.y + h, width: w, height: h };
}

function computeAxis(
  anchorStart: number,
  anchorSize: number,
  panelSize: number,
  align: MkOverlayAlign,
): number {
  if (align === "center") return anchorStart + (anchorSize - panelSize) / 2;
  if (align === "end") return anchorStart + anchorSize - panelSize;
  return anchorStart;
}

/** Positions an overlay panel using the probe-locked fixed-before-measure order (P-12) with viewport flip and 8px clamping. */
export function positionOverlayPanel(
  panel: HTMLElement,
  anchor: OverlayAnchor | null,
  opts: { side: MkOverlaySide; align: MkOverlayAlign; offset: number; matchAnchorWidth?: boolean },
): MkOverlaySide {
  const s = panel.style;
  s.position = "fixed";
  s.inset = "auto";
  s.margin = "0";
  s.visibility = "hidden";
  s.maxWidth = "";
  s.maxHeight = "";
  s.minWidth = "";
  panel.hidden = false;

  const vw = typeof window !== "undefined" ? window.innerWidth : 1024;
  const vh = typeof window !== "undefined" ? window.innerHeight : 768;
  const maxW = Math.max(120, vw - VIEWPORT_PAD * 2);
  const maxH = Math.max(80, vh - VIEWPORT_PAD * 2);
  s.maxWidth = `${maxW}px`;
  s.maxHeight = `${maxH}px`;

  const ar = anchor
    ? anchorToRect(anchor)
    : { left: VIEWPORT_PAD, top: VIEWPORT_PAD, right: VIEWPORT_PAD, bottom: VIEWPORT_PAD, width: 0, height: 0 };

  if (opts.matchAnchorWidth && ar.width > 0) {
    s.minWidth = `${Math.min(maxW, Math.round(ar.width))}px`;
  }

  const pr = rect(panel);
  const pw = Math.min(maxW, pr.width || panel.offsetWidth || 0);
  const ph = Math.min(maxH, pr.height || panel.offsetHeight || 0);
  const offset = Math.max(0, opts.offset);

  let side: MkOverlaySide = opts.side;
  if (side === "bottom" && ar.bottom + offset + ph > vh - VIEWPORT_PAD && ar.top - offset - ph >= VIEWPORT_PAD) {
    side = "top";
  } else if (side === "top" && ar.top - offset - ph < VIEWPORT_PAD && ar.bottom + offset + ph <= vh - VIEWPORT_PAD) {
    side = "bottom";
  } else if (side === "right" && ar.right + offset + pw > vw - VIEWPORT_PAD && ar.left - offset - pw >= VIEWPORT_PAD) {
    side = "left";
  } else if (side === "left" && ar.left - offset - pw < VIEWPORT_PAD && ar.right + offset + pw <= vw - VIEWPORT_PAD) {
    side = "right";
  }

  let left: number;
  let top: number;
  if (side === "bottom" || side === "top") {
    top = side === "bottom" ? ar.bottom + offset : ar.top - offset - ph;
    left = computeAxis(ar.left, ar.width, pw, opts.align);
  } else {
    left = side === "right" ? ar.right + offset : ar.left - offset - pw;
    top = computeAxis(ar.top, ar.height, ph, opts.align);
  }

  const maxLeft = Math.max(VIEWPORT_PAD, vw - VIEWPORT_PAD - pw);
  const maxTop = Math.max(VIEWPORT_PAD, vh - VIEWPORT_PAD - ph);
  left = Math.max(VIEWPORT_PAD, Math.min(maxLeft, left));
  top = Math.max(VIEWPORT_PAD, Math.min(maxTop, top));

  s.left = `${Math.round(left)}px`;
  s.top = `${Math.round(top)}px`;
  panel.setAttribute("data-side", side);
  s.visibility = "visible";
  return side;
}

function scheduleRepositionAll(): void {
  if (rafId || openStack.length === 0) return;
  const run = (): void => {
    rafId = 0;
    for (const entry of openStack) {
      if (!entry.overlay.host.isConnected) continue;
      positionOverlayPanel(entry.overlay.panel, entry.overlay.getAnchor(), entry.overlay.getPlacement());
    }
  };
  if (typeof requestAnimationFrame === "function") {
    rafId = requestAnimationFrame(run);
  } else {
    run();
  }
}

function handleDocumentPointerDown(event: Event): void {
  if (openStack.length === 0) return;
  const path = typeof event.composedPath === "function" ? event.composedPath() : [event.target];
  const snapshot = [...openStack];
  for (let i = snapshot.length - 1; i >= 0; i -= 1) {
    const entry = snapshot[i];
    const { overlay } = entry;
    if (!overlay.dismissOnOutside()) continue;
    const inside = path.includes(overlay.host) || path.includes(overlay.panel);
    if (!inside) {
      overlay.onDismiss("outside");
    }
  }
}

function handleOverlayEscape(event: KeyboardEvent): boolean {
  if (event.isComposing || openStack.length === 0) return false;
  for (let i = openStack.length - 1; i >= 0; i -= 1) {
    const entry = openStack[i];
    if (entry.overlay.dismissOnEscape()) {
      entry.overlay.onDismiss("escape");
      return true;
    }
  }
  return false;
}

function ensureGlobalListeners(): void {
  if (globalCleanups.length > 0 || typeof document === "undefined") return;
  initTriggerTracker();
  globalCleanups.push(
    on(document, "pointerdown", handleDocumentPointerDown, true),
    on(document, "scroll", scheduleRepositionAll, { capture: true, passive: true }),
    registerEscapeHandler(handleOverlayEscape),
  );
  if (typeof window !== "undefined") {
    globalCleanups.push(on(window, "resize", scheduleRepositionAll, { passive: true }));
  }
}

function teardownGlobalListenersIfEmpty(): void {
  if (openStack.length > 0) return;
  if (rafId && typeof cancelAnimationFrame === "function") {
    cancelAnimationFrame(rafId);
    rafId = 0;
  }
  while (globalCleanups.length > 0) {
    globalCleanups.pop()?.();
  }
}

function findEntryIndex(overlay: ManagedOverlay): number {
  return openStack.findIndex((e) => e.overlay === overlay);
}

/** Opens a managed overlay in top-layer (popover="manual") or fixed fallback mode and pushes it onto the stack. */
export function openManagedOverlay(overlay: ManagedOverlay, explicitTrigger?: Element | null): void {
  ensureGlobalListeners();

  if (overlay.kind === "menu") {
    for (const entry of [...openStack]) {
      if (entry.overlay.kind === "menu" && entry.overlay !== overlay) {
        entry.overlay.onDismiss("outside");
      }
    }
  }

  const existingIdx = findEntryIndex(overlay);
  const returnTarget = existingIdx >= 0 ? openStack[existingIdx].returnTarget : snapshotReturnTarget(explicitTrigger);
  if (existingIdx >= 0) openStack.splice(existingIdx, 1);
  openStack.push({ overlay, returnTarget });

  const { panel } = overlay;
  panel.style.position = "fixed";
  panel.style.inset = "auto";
  panel.style.margin = "0";
  panel.style.visibility = "hidden";
  panel.hidden = false;
  if (supportsManualPopover(panel)) {
    if (panel.getAttribute("popover") !== "manual") panel.setAttribute("popover", "manual");
    try {
      if (!panel.matches(":popover-open")) {
        (panel as HTMLElement & { showPopover(): void }).showPopover();
      }
    } catch {
      try {
        (panel as HTMLElement & { showPopover(): void }).showPopover();
      } catch {}
    }
  } else {
    panel.removeAttribute("popover");
  }

  positionOverlayPanel(panel, overlay.getAnchor(), overlay.getPlacement());
}

/** Closes a managed overlay, hides its top-layer/fallback surface, and restores trigger focus when appropriate. */
export function closeManagedOverlay(overlay: ManagedOverlay, restoreFocusNow: boolean): void {
  const idx = findEntryIndex(overlay);
  const returnTarget = idx >= 0 ? openStack[idx].returnTarget : null;
  if (idx >= 0) openStack.splice(idx, 1);

  const { panel } = overlay;
  if (supportsManualPopover(panel)) {
    try {
      (panel as HTMLElement & { hidePopover(): void }).hidePopover();
    } catch {}
  }
  panel.hidden = true;
  panel.style.visibility = "";
  teardownGlobalListenersIfEmpty();

  if (restoreFocusNow && overlay.returnFocus()) {
    restoreReturnTarget(returnTarget);
  }
}

/** Repositions a currently open managed overlay without altering stack order. */
export function repositionManagedOverlay(overlay: ManagedOverlay): void {
  if (findEntryIndex(overlay) < 0) return;
  positionOverlayPanel(overlay.panel, overlay.getAnchor(), overlay.getPlacement());
}
