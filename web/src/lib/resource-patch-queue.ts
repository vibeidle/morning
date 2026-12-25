import { type QueryClient } from "@tanstack/react-query";

export type QueuedPatch<T> = {
  patch: Partial<T>;
};

export type EnqueueResourcePatchOptions<T extends object> = {
  resourceKey: string;
  queryKey: readonly unknown[];
  patch: Partial<T>;
  defaultBase: T;
  isConfirmed?: (existing: T | undefined) => existing is T;
  send: (patch: Partial<T>) => Promise<T>;
  onStart?: () => void;
  onSettle?: () => void;
  onSuccess?: (updated: T) => void;
  onError?: (error: unknown) => void;
};

type InternalQueuedItem<T extends object> = {
  patch: Partial<T>;
  queryKey: readonly unknown[];
  defaultBase: T;
  send: (patch: Partial<T>) => Promise<T>;
  onSettle?: () => void;
  onSuccess?: (updated: T) => void;
  onError?: (error: unknown) => void;
  resolveDone: () => void;
};

type ResourceQueueState<T extends object> = {
  running: boolean;
  confirmed: T | undefined;
  items: InternalQueuedItem<T>[];
};

/**
 * applyQueuedPatches merges queued partial patches left-to-right onto `base` without mutating `base`.
 */
export function applyQueuedPatches<T>(base: T, items: readonly QueuedPatch<T>[]): T {
  let acc = base;
  for (const item of items) {
    acc = { ...acc, ...item.patch };
  }
  return acc;
}

/**
 * clearUnconfirmedCache discards a temporary optimistic cache entry when no server baseline was ever confirmed,
 * resetting observed queries so active observers refetch the authoritative state.
 */
export function clearUnconfirmedCache(queryClient: QueryClient, queryKey: readonly unknown[]): void {
  const existing = queryClient.getQueryCache().find({ queryKey, exact: true });
  if (existing && existing.getObserversCount() > 0) {
    void queryClient.resetQueries({ queryKey, exact: true });
  } else {
    queryClient.removeQueries({ queryKey, exact: true });
    void queryClient.invalidateQueries({ queryKey, exact: true });
  }
}

/**
 * ResourcePatchQueue serializes single-flight optimistic partial writes per resource key.
 * Concurrent writes accumulate optimistically, 4xx failures roll back only the failed patch,
 * and failed writes with no confirmed server baseline purge temporary optimistic cache entries.
 */
export class ResourcePatchQueue {
  private readonly queryClient: QueryClient;
  private readonly queues = new Map<string, ResourceQueueState<object>>();

  constructor(queryClient: QueryClient) {
    this.queryClient = queryClient;
  }

  enqueue<T extends object>(options: EnqueueResourcePatchOptions<T>): Promise<void> {
    const {
      resourceKey,
      queryKey,
      patch,
      defaultBase,
      isConfirmed,
      send,
      onStart,
      onSettle,
      onSuccess,
      onError,
    } = options;

    let queue = this.queues.get(resourceKey) as ResourceQueueState<T> | undefined;
    if (!queue) {
      queue = { running: false, confirmed: undefined, items: [] };
      this.queues.set(resourceKey, queue as unknown as ResourceQueueState<object>);
    }

    if (!queue.running && queue.items.length === 0) {
      const existing = this.queryClient.getQueryData<T>(queryKey);
      queue.confirmed = isConfirmed ? (isConfirmed(existing) ? existing : undefined) : existing;
    }

    onStart?.();

    let resolveDone!: () => void;
    const done = new Promise<void>((resolve) => {
      resolveDone = resolve;
    });

    queue.items.push({
      patch,
      queryKey,
      defaultBase,
      send,
      onSettle,
      onSuccess,
      onError,
      resolveDone,
    });

    const base = queue.confirmed ?? defaultBase;
    this.queryClient.setQueryData<T>(queryKey, applyQueuedPatches(base, queue.items));

    if (!queue.running) {
      void this.drain(resourceKey, queue);
    }

    return done;
  }

  private async drain<T extends object>(resourceKey: string, queue: ResourceQueueState<T>): Promise<void> {
    queue.running = true;
    try {
      while (queue.items.length > 0) {
        const current = queue.items[0];
        try {
          await this.queryClient.cancelQueries({ queryKey: current.queryKey, exact: true });
          const updated = await current.send(current.patch);
          await this.queryClient.cancelQueries({ queryKey: current.queryKey, exact: true });
          queue.items.shift();
          queue.confirmed = updated;
          this.queryClient.setQueryData<T>(current.queryKey, applyQueuedPatches(updated, queue.items));
          current.onSuccess?.(updated);
        } catch (error) {
          current.onError?.(error);
          queue.items.shift();
          if (queue.confirmed !== undefined) {
            this.queryClient.setQueryData<T>(current.queryKey, applyQueuedPatches(queue.confirmed, queue.items));
          } else if (queue.items.length > 0) {
            this.queryClient.setQueryData<T>(current.queryKey, applyQueuedPatches(current.defaultBase, queue.items));
          } else {
            clearUnconfirmedCache(this.queryClient, current.queryKey);
          }
        } finally {
          current.onSettle?.();
          current.resolveDone();
        }
      }
    } finally {
      queue.running = false;
      if (queue.items.length === 0) {
        queue.confirmed = undefined;
        if (this.queues.get(resourceKey) === (queue as unknown as ResourceQueueState<object>)) {
          this.queues.delete(resourceKey);
        }
      }
    }
  }
}
