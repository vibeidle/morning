import { observeOnceVisible } from "./dom";

/** Automatic retry delays (ms) before giving up on a failed media load (jittered by ±25%). */
export const MEDIA_RETRY_DELAYS = [1000, 3000, 8000] as const;

/** Maximum concurrent media loads per origin pool. */
export const MEDIA_CONCURRENCY = 4;

interface Waiter {
  state: "waiting" | "granted" | "done";
  grant: () => void;
}

const pools = new Map<string, { active: number; queue: Waiter[] }>();

/** Groups media load concurrency by origin host for HTTP(S) URLs, or a shared files pool for bridge refs. */
export function mediaPoolOf(resolvedUrl: string, isMediaRef: boolean): string {
  if (isMediaRef) return "files";
  try {
    return new URL(resolvedUrl).host || "external";
  } catch {
    return "external";
  }
}

/** Acquires a concurrency slot in the named pool and returns an idempotent release function. */
export function acquireMediaSlot(poolKey: string, grant: () => void): () => void {
  let pool = pools.get(poolKey);
  if (!pool) {
    pool = { active: 0, queue: [] };
    pools.set(poolKey, pool);
  }
  const waiter: Waiter = { state: "waiting", grant };
  const start = (w: Waiter): void => {
    pool.active += 1;
    w.state = "granted";
    w.grant();
  };
  if (pool.active < MEDIA_CONCURRENCY) {
    start(waiter);
  } else {
    pool.queue.push(waiter);
  }
  return (): void => {
    const previous = waiter.state;
    waiter.state = "done";
    if (previous === "waiting") {
      const idx = pool.queue.indexOf(waiter);
      if (idx >= 0) pool.queue.splice(idx, 1);
      return;
    }
    if (previous !== "granted") return;
    pool.active = Math.max(0, pool.active - 1);
    const next = pool.queue.shift();
    if (next) start(next);
  };
}

/** Computes a ±25% jittered retry delay in milliseconds for the given retry attempt index. */
export function jitteredRetryDelay(attempt: number): number {
  const base = MEDIA_RETRY_DELAYS[Math.min(attempt, MEDIA_RETRY_DELAYS.length - 1)];
  return Math.round(base * (0.75 + Math.random() * 0.5));
}

/** Appends a cache-busting retry query parameter when nonce > 0. */
export function withRetryNonce(url: string, nonce: number): string {
  return nonce > 0 ? `${url}${url.includes("?") ? "&" : "?"}r=${nonce}` : url;
}

/** Observes an element with the module-level 400px IntersectionObserver and invokes onVisible once. */
export function observeMediaVisibility(target: Element, onVisible: () => void): () => void {
  return observeOnceVisible("400px", target, onVisible);
}
