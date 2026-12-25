import { getMorningBridge } from "./dom";

/** Internal interface implemented by <mk-composer> instances registered with the singleton router. */
export interface RoutedComposer extends HTMLElement {
  readonly disabled: boolean;
  readonly acceptDrops: boolean;
  readonly acceptDraftInsert: boolean;
  insertText(text: string): void;
  focus(options?: FocusOptions): void;
  handleUploadFrame(frame: MorningViewUploadFrame): void;
}

interface PendingUploadBuffer {
  frames: MorningViewUploadFrame[];
  timer: ReturnType<typeof setTimeout>;
}

const BUFFER_TTL_MS = 10_000;
const TERMINAL_STATUSES = new Set<MorningViewUploadFrame["status"]>(["ready", "error", "canceled"]);

const connectedComposers = new Set<RoutedComposer>();
const focusOrder: RoutedComposer[] = [];
const uploadOwners = new Map<string, RoutedComposer>();
const pendingFrames = new Map<string, PendingUploadBuffer>();
const discardedUploads = new Map<string, ReturnType<typeof setTimeout>>();

let subscribedBridge: MorningViewBridge | undefined;
let unsubUpload: (() => void) | undefined;
let unsubDraft: (() => void) | undefined;

function isElementVisible(el: HTMLElement): boolean {
  let cur: Element | null = el;
  while (cur) {
    if (cur instanceof HTMLElement) {
      if (cur.hidden || cur.hasAttribute("inert")) return false;
      if (cur.style.display === "none" || cur.style.visibility === "hidden") return false;
      if (typeof getComputedStyle === "function") {
        const cs = getComputedStyle(cur);
        if (cs.display === "none" || cs.visibility === "hidden") return false;
      }
    }
    const parent: Element | null = cur.parentElement;
    if (parent) {
      cur = parent;
    } else {
      const root = cur.getRootNode();
      cur = root instanceof ShadowRoot ? root.host : null;
    }
  }
  return true;
}

function isComposerElement(node: Element): node is RoutedComposer {
  return connectedComposers.has(node as RoutedComposer);
}

function pickRecentEligible(predicate: (c: RoutedComposer) => boolean, scope?: Element): RoutedComposer | null {
  for (let i = focusOrder.length - 1; i >= 0; i -= 1) {
    const c = focusOrder[i];
    if (connectedComposers.has(c) && (!scope || scope.contains(c)) && predicate(c)) return c;
  }
  for (const c of connectedComposers) {
    if ((!scope || scope.contains(c)) && predicate(c)) return c;
  }
  return null;
}

function canAcceptDrop(c: RoutedComposer): boolean {
  return c.isConnected && !c.disabled && c.acceptDrops && isElementVisible(c);
}

function canAcceptDraft(c: RoutedComposer): boolean {
  return c.isConnected && !c.disabled && c.acceptDraftInsert && isElementVisible(c);
}

function resolveDropTarget(point?: { x: number; y: number }): RoutedComposer | null {
  if (
    point &&
    typeof point.x === "number" &&
    typeof point.y === "number" &&
    typeof document !== "undefined" &&
    typeof document.elementFromPoint === "function"
  ) {
    let node: Element | null = document.elementFromPoint(point.x, point.y);
    while (node) {
      if (isComposerElement(node) && canAcceptDrop(node)) return node;
      if (node.hasAttribute("data-mk-drop-scope")) {
        const hit = pickRecentEligible(canAcceptDrop, node);
        if (hit) return hit;
      }
      const parent: Element | null = node.parentElement;
      if (parent) {
        node = parent;
      } else {
        const root = node.getRootNode();
        node = root instanceof ShadowRoot ? root.host : null;
      }
    }
  }
  return pickRecentEligible(canAcceptDrop);
}

function deliverFrame(owner: RoutedComposer, frame: MorningViewUploadFrame): void {
  if (TERMINAL_STATUSES.has(frame.status)) uploadOwners.delete(frame.uploadID);
  owner.handleUploadFrame(frame);
}

function handleIncomingUploadFrame(frame: MorningViewUploadFrame): void {
  if (!frame || typeof frame.uploadID !== "string" || !frame.uploadID) return;
  const discardedTimer = discardedUploads.get(frame.uploadID);
  if (discardedTimer !== undefined) {
    if (TERMINAL_STATUSES.has(frame.status)) {
      clearTimeout(discardedTimer);
      discardedUploads.delete(frame.uploadID);
    }
    return;
  }
  const existing = uploadOwners.get(frame.uploadID);
  if (existing) {
    deliverFrame(existing, frame);
    return;
  }
  if (frame.origin === "drop") {
    const target = resolveDropTarget(frame.point);
    if (!target) return;
    if (!TERMINAL_STATUSES.has(frame.status)) uploadOwners.set(frame.uploadID, target);
    target.handleUploadFrame(frame);
    return;
  }
  let buf = pendingFrames.get(frame.uploadID);
  if (!buf) {
    const timer = setTimeout(() => pendingFrames.delete(frame.uploadID), BUFFER_TTL_MS);
    buf = { frames: [], timer };
    pendingFrames.set(frame.uploadID, buf);
  }
  buf.frames.push(frame);
}

function handleIncomingDraftInsert(text: string): boolean {
  const target = pickRecentEligible(canAcceptDraft);
  if (!target) return false;
  target.insertText(text);
  try {
    target.focus();
  } catch {}
  return true;
}

/** Ensures the singleton router has exactly one bridge subscription for upload frames and draft inserts. */
export function ensureKitRouter(): void {
  const bridge = getMorningBridge();
  if (bridge === subscribedBridge) return;
  unsubUpload?.();
  unsubDraft?.();
  unsubUpload = undefined;
  unsubDraft = undefined;
  for (const buf of pendingFrames.values()) clearTimeout(buf.timer);
  pendingFrames.clear();
  for (const timer of discardedUploads.values()) clearTimeout(timer);
  discardedUploads.clear();
  uploadOwners.clear();
  subscribedBridge = bridge;
  if (!bridge) return;
  if (typeof bridge.files?.onUpload === "function") {
    unsubUpload = bridge.files.onUpload(handleIncomingUploadFrame);
  }
  if (typeof bridge.ui?.onDraftInsert === "function") {
    unsubDraft = bridge.ui.onDraftInsert(handleIncomingDraftInsert);
  } else if (typeof bridge.onDraftInsert === "function") {
    unsubDraft = bridge.onDraftInsert(handleIncomingDraftInsert);
  }
}

/** Registers a connected <mk-composer> with the singleton router. */
export function registerComposer(composer: RoutedComposer): void {
  ensureKitRouter();
  connectedComposers.add(composer);
}

/** Unregisters a disconnected <mk-composer> and clears its focus and upload ownership entries. */
export function unregisterComposer(composer: RoutedComposer): void {
  connectedComposers.delete(composer);
  const idx = focusOrder.indexOf(composer);
  if (idx >= 0) focusOrder.splice(idx, 1);
  for (const [uploadID, owner] of uploadOwners) {
    if (owner === composer) uploadOwners.delete(uploadID);
  }
}

/** Records a composer as the most recently focused connected instance. */
export function markComposerFocused(composer: RoutedComposer): void {
  if (!connectedComposers.has(composer)) return;
  const idx = focusOrder.indexOf(composer);
  if (idx >= 0) focusOrder.splice(idx, 1);
  focusOrder.push(composer);
}

/** Binds an uploadID to its owning composer and replays any frames buffered before promise resolution. */
export function claimUpload(uploadID: string, composer: RoutedComposer): void {
  if (!uploadID || !connectedComposers.has(composer)) return;
  uploadOwners.set(uploadID, composer);
  const buffered = pendingFrames.get(uploadID);
  if (!buffered) return;
  clearTimeout(buffered.timer);
  pendingFrames.delete(uploadID);
  for (const frame of buffered.frames) {
    deliverFrame(composer, frame);
  }
}

/** Discards an uploadID, purging any buffered early frames and suppressing late frames for that canceled upload. */
export function discardUpload(uploadID: string): void {
  if (!uploadID) return;
  uploadOwners.delete(uploadID);
  const buffered = pendingFrames.get(uploadID);
  if (buffered) {
    clearTimeout(buffered.timer);
    pendingFrames.delete(uploadID);
  }
  const prevTimer = discardedUploads.get(uploadID);
  if (prevTimer !== undefined) clearTimeout(prevTimer);
  discardedUploads.set(
    uploadID,
    setTimeout(() => discardedUploads.delete(uploadID), BUFFER_TTL_MS),
  );
}

/** Releases an uploadID from the ownership table (e.g., on explicit cancel). */
export function releaseUpload(uploadID: string): void {
  discardUpload(uploadID);
}
