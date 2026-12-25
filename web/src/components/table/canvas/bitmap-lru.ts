import type { BitmapLruStats, CanvasAttachmentItem } from "./types";

export const MAX_BITMAP_LRU_ENTRIES = 256;
export const MAX_BITMAP_DECODE_CONCURRENCY = 4;
export const MAX_DECODE_IMAGE_BYTES = 16 * 1024 * 1024;
export const NEGATIVE_CACHE_TTL_MS = 60_000;
export const MAX_NEGATIVE_CACHE_ENTRIES = 512;

export interface BitmapLike {
  width: number;
  height: number;
  close?: () => void;
}

export type BitmapEntry =
  | { state: "ready"; bitmap: BitmapLike }
  | { state: "badge"; reason: "oversized" | "svg" | "non-image" | "missing" | "error"; label: string };

export type BitmapDecoder = (url: string) => Promise<BitmapLike>;

interface QueuedDecode {
  key: string;
  url: string;
  mode: "bitmap" | "image";
}

function closeIfBitmap(bitmap: BitmapLike | undefined): boolean {
  if (bitmap && typeof bitmap.close === "function") {
    bitmap.close();
    return true;
  }
  return false;
}

/**
 * Bounded 256-entry LRU cache supporting both ImageBitmap attachment thumbnails and
 * HTMLImageElement avatars (bypassing CSP connect-src 'self' & 302 object-storage redirects),
 * with concurrency cap 4, bounded negative cache for 404/network errors, and mandatory
 * ImageBitmap.close() on eviction and disposal.
 */
export class BitmapLRU {
  private readonly maxEntries: number;
  private readonly maxConcurrent: number;
  private readonly decoder: BitmapDecoder;
  private readonly imageDecoder: BitmapDecoder;
  private readonly negativeCacheTtlMs: number;
  private readonly maxNegativeEntries: number;
  private readonly now: () => number;
  private readonly cache = new Map<string, BitmapEntry>();
  private readonly negativeCache = new Map<string, number>();
  private readonly seenBadgeIds = new Set<string>();
  private readonly queuedKeys = new Set<string>();
  private readonly queue: QueuedDecode[] = [];
  private readonly listeners = new Set<(key: string) => void>();

  private inFlight = 0;
  private hits = 0;
  private misses = 0;
  private evictions = 0;
  private closedCount = 0;
  private badgeCount = 0;
  private decodedCount = 0;
  private disposed = false;

  constructor(options?: {
    maxEntries?: number;
    maxConcurrent?: number;
    decoder?: BitmapDecoder;
    imageDecoder?: BitmapDecoder;
    negativeCacheTtlMs?: number;
    maxNegativeEntries?: number;
    now?: () => number;
  }) {
    this.maxEntries = options?.maxEntries ?? MAX_BITMAP_LRU_ENTRIES;
    this.maxConcurrent = options?.maxConcurrent ?? MAX_BITMAP_DECODE_CONCURRENCY;
    this.decoder = options?.decoder ?? defaultBrowserBitmapDecoder;
    this.imageDecoder = options?.imageDecoder ?? defaultHtmlImageDecoder;
    this.negativeCacheTtlMs = options?.negativeCacheTtlMs ?? NEGATIVE_CACHE_TTL_MS;
    this.maxNegativeEntries = options?.maxNegativeEntries ?? MAX_NEGATIVE_CACHE_ENTRIES;
    this.now = options?.now ?? (() => Date.now());
  }

  public subscribe(listener: (key: string) => void): () => void {
    this.disposed = false;
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  public getOrLoad(item: CanvasAttachmentItem): BitmapEntry | null {
    if (this.disposed) return null;
    const immediateBadge = classifyImmediateBadge(item);
    if (immediateBadge) {
      if (!this.seenBadgeIds.has(item.id)) {
        this.seenBadgeIds.add(item.id);
        this.badgeCount += 1;
      }
      return immediateBadge;
    }

    const key = item.thumbUrl ?? item.url ?? item.id;
    const existing = this.cache.get(key);
    if (existing) {
      this.hits += 1;
      this.cache.delete(key);
      this.cache.set(key, existing);
      return existing;
    }

    this.misses += 1;
    const sourceUrl = item.thumbUrl ?? item.url;
    if (!sourceUrl) {
      const missing: BitmapEntry = { state: "badge", reason: "missing", label: "MISS" };
      if (!this.seenBadgeIds.has(item.id)) {
        this.seenBadgeIds.add(item.id);
        this.badgeCount += 1;
      }
      return missing;
    }

    if (!this.queuedKeys.has(key)) {
      this.queuedKeys.add(key);
      this.queue.push({ key, url: sourceUrl, mode: "bitmap" });
      this.pumpQueue();
    }
    return null;
  }

  /**
   * Loads an image URL via HTMLImageElement (img-src, no CORS preflight) and caches the decoded
   * CanvasImageSource in the shared LRU. Failed URLs are recorded in the bounded negative cache
   * to prevent infinite repaint loops on 404 or offline URLs.
   */
  public getOrLoadImage(url: string): BitmapEntry | null {
    if (this.disposed || !url) return null;
    const key = `img:${url}`;

    const failedUntil = this.negativeCache.get(key);
    if (failedUntil !== undefined) {
      if (this.now() < failedUntil) {
        this.hits += 1;
        return { state: "badge", reason: "error", label: "ERR" };
      }
      this.negativeCache.delete(key);
    }

    const existing = this.cache.get(key);
    if (existing) {
      this.hits += 1;
      this.cache.delete(key);
      this.cache.set(key, existing);
      return existing;
    }

    this.misses += 1;
    if (!this.queuedKeys.has(key)) {
      this.queuedKeys.add(key);
      this.queue.push({ key, url, mode: "image" });
      this.pumpQueue();
    }
    return null;
  }

  public isNegativelyCached(url: string): boolean {
    const key = `img:${url}`;
    const failedUntil = this.negativeCache.get(key);
    return failedUntil !== undefined && this.now() < failedUntil;
  }

  public getStats(): BitmapLruStats {
    return {
      size: this.cache.size,
      maxEntries: this.maxEntries,
      hits: this.hits,
      misses: this.misses,
      evictions: this.evictions,
      closedCount: this.closedCount,
      inFlight: this.inFlight,
      badgeCount: this.badgeCount,
      decodedCount: this.decodedCount,
    };
  }

  public dispose(): void {
    this.disposed = true;
    this.queue.length = 0;
    this.queuedKeys.clear();
    for (const entry of this.cache.values()) {
      if (entry.state === "ready" && closeIfBitmap(entry.bitmap)) {
        this.closedCount += 1;
      }
    }
    this.cache.clear();
    this.negativeCache.clear();
    this.listeners.clear();
  }

  private recordNegative(key: string): void {
    this.negativeCache.delete(key);
    this.negativeCache.set(key, this.now() + this.negativeCacheTtlMs);
    while (this.negativeCache.size > this.maxNegativeEntries) {
      const oldestKey = this.negativeCache.keys().next().value;
      if (oldestKey === undefined) break;
      this.negativeCache.delete(oldestKey);
    }
  }

  private put(key: string, entry: BitmapEntry): void {
    const previous = this.cache.get(key);
    if (previous) {
      if (previous.state === "ready" && closeIfBitmap(previous.bitmap)) {
        this.closedCount += 1;
      }
      this.cache.delete(key);
    }
    this.cache.set(key, entry);
    while (this.cache.size > this.maxEntries) {
      const oldestKey = this.cache.keys().next().value;
      if (oldestKey === undefined) break;
      const oldest = this.cache.get(oldestKey);
      this.cache.delete(oldestKey);
      this.evictions += 1;
      if (oldest?.state === "ready" && closeIfBitmap(oldest.bitmap)) {
        this.closedCount += 1;
      }
    }
  }

  private pumpQueue(): void {
    while (!this.disposed && this.inFlight < this.maxConcurrent && this.queue.length > 0) {
      const task = this.queue.shift();
      if (!task) break;
      this.inFlight += 1;
      void this.runDecode(task);
    }
  }

  private async runDecode(task: QueuedDecode): Promise<void> {
    try {
      const decodeFn = task.mode === "image" ? this.imageDecoder : this.decoder;
      const bitmap = await decodeFn(task.url);
      if (this.disposed) {
        if (closeIfBitmap(bitmap)) {
          this.closedCount += 1;
        }
        return;
      }
      this.decodedCount += 1;
      this.negativeCache.delete(task.key);
      this.put(task.key, { state: "ready", bitmap });
      this.notify(task.key);
    } catch {
      if (!this.disposed) {
        this.badgeCount += 1;
        if (task.mode === "image") {
          this.recordNegative(task.key);
        } else {
          this.put(task.key, { state: "badge", reason: "error", label: "ERR" });
        }
        this.notify(task.key);
      }
    } finally {
      this.inFlight -= 1;
      this.queuedKeys.delete(task.key);
      this.pumpQueue();
    }
  }

  private notify(key: string): void {
    for (const listener of this.listeners) {
      listener(key);
    }
  }
}

export type BadgeBitmapEntry = Extract<BitmapEntry, { state: "badge" }>;

export function classifyImmediateBadge(item: CanvasAttachmentItem): BadgeBitmapEntry | null {
  if (item.status === "missing") {
    return { state: "badge", reason: "missing", label: "MISS" };
  }
  if (item.status === "failed") {
    return { state: "badge", reason: "error", label: "ERR" };
  }
  if (item.status === "pending") {
    return { state: "badge", reason: "non-image", label: "…" };
  }
  const lowerExt = item.ext.toLowerCase();
  const lowerMime = item.mimeType.toLowerCase();
  if (lowerExt === "svg" || lowerMime === "image/svg+xml") {
    return { state: "badge", reason: "svg", label: "SVG" };
  }
  if (item.size > MAX_DECODE_IMAGE_BYTES) {
    return { state: "badge", reason: "oversized", label: ">16M" };
  }
  const isImage =
    item.kind === "image" ||
    lowerMime.startsWith("image/") ||
    ["png", "jpg", "jpeg", "gif", "webp", "avif", "bmp"].includes(lowerExt);
  if (!isImage) {
    return { state: "badge", reason: "non-image", label: (item.ext || "FILE").toUpperCase().slice(0, 4) };
  }
  return null;
}

/**
 * Loads an image via native HTMLImageElement (governed by img-src, not connect-src)
 * without setting crossOrigin so cross-origin & 302 object-storage images render cleanly.
 * Note: drawing un-CORSed images taints the grid canvas; grid canvas must never call
 * getImageData / toDataURL / toBlob.
 */
export async function defaultHtmlImageDecoder(url: string): Promise<BitmapLike> {
  if (typeof Image === "undefined") {
    throw new Error("Image unavailable");
  }
  const img = new Image();
  img.referrerPolicy = "no-referrer";
  img.src = url;
  if (typeof img.decode === "function") {
    await img.decode();
  } else {
    await new Promise<void>((resolve, reject) => {
      img.onload = () => resolve();
      img.onerror = () => reject(new Error("Image load failed"));
    });
  }
  const width = img.naturalWidth || img.width;
  const height = img.naturalHeight || img.height;
  if (width <= 0 || height <= 0) {
    throw new Error("Decoded image has zero dimensions");
  }
  return img;
}

async function defaultBrowserBitmapDecoder(url: string): Promise<BitmapLike> {
  if (typeof createImageBitmap === "function" && typeof fetch === "function") {
    try {
      const response = await fetch(url);
      if (response.ok) {
        const blob = await response.blob();
        return await createImageBitmap(blob);
      }
    } catch {
      void 0;
    }
  }
  return defaultHtmlImageDecoder(url);
}
