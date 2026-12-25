import type { Query, QueryCache, QueryClient, QueryFilters, QueryKey } from "@tanstack/react-query";

/**
 * Realtime events are published after the server stored what they announce, but a read that is
 * already in flight started before it and its result cannot contain the event. Writing a patch
 * now only means the result overwrites it, and React Query's invalidateQueries does not read
 * again for such an entry: with no data yet it just returns the running request. Applying an
 * event therefore looks at the entry first — while a request is in flight the entry is patched for
 * display and read once more after that request settles; a settled entry takes the patch, or the
 * ordinary invalidate, and is not read again.
 *
 * Every request in flight replaces the whole cached data when it settles, a page load included:
 * infiniteQueryBehavior captures the loaded pages when the request starts and the query stores the
 * result it composed from them, so a request that started before the event drops the patch too.
 * A patch applied while a request is in flight is kept as that entry's pending patch: the result
 * of a request that was already running replays it, so content that is already on screen does not
 * disappear until the follow-up read returns; the follow-up read started afterwards clears the
 * pending patches, because from then on the server's result is the answer.
 */

/** Patch transforms the data of one entry. Every caller upserts or removes by ID, so replaying it is safe. */
type Patch = (data: unknown) => unknown;

/** Pending keeps the patches of one entry that a write-back of an already running request must keep. */
type Pending = {
  /** reads is the number of requests the entry had started when these patches were applied. */
  reads: number;
  patches: Patch[];
};

/** pending holds the patches whose confirming read has not returned yet. */
const pending = new WeakMap<Query, Pending>();
/** reads counts the requests each entry has started, so a result can be attributed to one of them. */
const reads = new WeakMap<Query, number>();
/** watched holds the caches whose updates are already followed. */
const watched = new WeakSet<QueryCache>();

function readCount(query: Query): number {
  return reads.get(query) ?? 0;
}

/** asPatch drops the caller's data type, which belongs to the entry the patch is applied to. */
function asPatch<T>(update: (data: T | undefined) => T | undefined): Patch {
  return (data) => update(data as T | undefined);
}

/**
 * watch follows one cache's updates. A request announces itself with a `fetch` action before its
 * queryFn runs, and its result arrives as a non-manual `success` action; manual successes are the
 * patches themselves. Counting the announced requests tells the result of a request that was
 * already running when a patch was applied from the result of a request that started afterwards.
 * 5.104.1 starts a request while another one runs only after cancelling the running one silently,
 * and a silently cancelled request dispatches no result, so every result belongs to the newest
 * announced request.
 */
function watch(client: QueryClient): void {
  const cache = client.getQueryCache();
  if (watched.has(cache)) return;
  watched.add(cache);
  cache.subscribe((event) => {
    if (event.type !== "updated") return;
    const { query, action } = event;
    if (action.type === "fetch") {
      reads.set(query, readCount(query) + 1);
      return;
    }
    if (action.type !== "success" || action.manual) return;
    const entry = pending.get(query);
    if (!entry) return;
    if (readCount(query) !== entry.reads) {
      pending.delete(query);
      return;
    }
    client.setQueryData(query.queryKey, (data) => entry.patches.reduce<unknown>((current, patch) => patch(current), data));
  });
}

/**
 * register books `patch` for the entry's running request. A request that started after earlier
 * patches was sent when they were stored already, so its result holds them; only the patches
 * applied during the current request are kept for replay.
 */
function register(query: Query, patch: Patch): void {
  const current = readCount(query);
  const entry = pending.get(query);
  if (entry && entry.reads === current) entry.patches.push(patch);
  else pending.set(query, { reads: current, patches: [patch] });
}

/** rereading holds entries that already have their follow-up read booked, so a burst of events costs one read. */
const rereading = new WeakSet<Query>();

/** reread marks the entry stale immediately so a remount still reads it, and schedules one read after the current request settles. */
function reread(client: QueryClient, query: Query): void {
  if (query.state.fetchStatus === "idle") {
    void client.invalidateQueries({ queryKey: query.queryKey, exact: true });
    return;
  }
  if (rereading.has(query)) return;
  rereading.add(query);
  query.invalidate();
  const settle = () => {
    rereading.delete(query);
    void client.invalidateQueries({ queryKey: query.queryKey, exact: true });
  };
  const running = query.promise;
  if (running) void running.then(settle, settle);
  else settle();
}

/**
 * patchLive applies a realtime event to every cached entry matching `filters`, the way
 * setQueriesData does. An entry with no data yet cannot take the patch and is only read again; an
 * entry with a request in flight takes the patch so the event shows at once, and keeps it as a
 * pending patch until that request's older result has been replayed and a follow-up read confirms
 * it. A settled entry keeps the patch and is not read again.
 */
export function patchLive<T>(client: QueryClient, filters: QueryFilters, update: (data: T | undefined) => T | undefined): void {
  watch(client);
  for (const query of client.getQueryCache().findAll(filters)) {
    if (query.state.data === undefined) {
      reread(client, query);
      continue;
    }
    client.setQueryData<T>(query.queryKey, update);
    if (query.state.fetchStatus === "idle") continue;
    register(query, asPatch(update));
    reread(client, query);
  }
}

/**
 * patchNow applies the patch even while a request is in flight, then reads again once that request
 * settles: the result replaces the patch, and the follow-up read has both. A writer whose own data
 * must show at once uses this — the assistant's stream does, which also runs before the entry
 * exists, so the patch creates it.
 */
export function patchNow<T>(client: QueryClient, queryKey: QueryKey, update: (data: T | undefined) => T | undefined): void {
  watch(client);
  client.setQueryData<T>(queryKey, update);
  for (const query of client.getQueryCache().findAll({ queryKey, exact: true })) {
    if (query.state.fetchStatus === "idle") continue;
    register(query, asPatch(update));
    reread(client, query);
  }
}

/**
 * refreshLive marks every cached entry matching `filters` stale and reads it again, the way
 * invalidateQueries does, except that a request in flight is awaited instead of being restarted.
 */
export function refreshLive(client: QueryClient, filters: QueryFilters = {}): void {
  for (const query of client.getQueryCache().findAll(filters)) reread(client, query);
}

/**
 * CoalescedLiveRefresher throttles realtime refreshes per exact QueryKey using a leading-edge +
 * trailing-window (default 1200ms) strategy so bursts of WebSocket frames never trigger request storms.
 */
export class CoalescedLiveRefresher {
  private readonly entries = new Map<
    string,
    { queryKey: QueryKey; lastFlushedAt: number | null; timer?: ReturnType<typeof setTimeout> }
  >();
  private disposed = false;

  constructor(
    private readonly client: QueryClient,
    private readonly windowMs = 1200,
    private readonly now: () => number = () => Date.now(),
  ) {}

  scheduleKey(queryKey: QueryKey): void {
    if (this.disposed) return;
    const id = JSON.stringify(queryKey);
    const currentNow = this.now();
    let entry = this.entries.get(id);
    if (!entry) {
      entry = { queryKey, lastFlushedAt: null };
      this.entries.set(id, entry);
    } else {
      entry.queryKey = queryKey;
    }

    if (entry.lastFlushedAt === null) {
      entry.lastFlushedAt = currentNow;
      refreshLive(this.client, { queryKey: entry.queryKey, exact: true });
      return;
    }
    const elapsed = currentNow - entry.lastFlushedAt;
    if (elapsed >= this.windowMs && entry.timer === undefined) {
      entry.lastFlushedAt = currentNow;
      refreshLive(this.client, { queryKey: entry.queryKey, exact: true });
      return;
    }
    if (entry.timer !== undefined) return;
    const delay = Math.max(0, this.windowMs - elapsed);
    entry.timer = setTimeout(() => {
      if (this.disposed) return;
      entry.timer = undefined;
      entry.lastFlushedAt = this.now();
      refreshLive(this.client, { queryKey: entry.queryKey, exact: true });
    }, delay);
  }

  /**
   * scheduleMatching locates cached queries matching `filters` (active by default) and schedules
   * each concrete queryKey independently through the per-key throttle window.
   */
  scheduleMatching(filters: QueryFilters): void {
    if (this.disposed) return;
    const queries = this.client.getQueryCache().findAll(filters);
    for (const query of queries) {
      this.scheduleKey(query.queryKey);
    }
  }

  dispose(): void {
    this.disposed = true;
    for (const entry of this.entries.values()) {
      if (entry.timer !== undefined) {
        clearTimeout(entry.timer);
      }
    }
    this.entries.clear();
  }
}

type SharedRefresherSlot = {
  refresher: CoalescedLiveRefresher;
  refs: number;
};

const sharedRefreshers = new WeakMap<QueryClient, Map<number, SharedRefresherSlot>>();

/**
 * acquireSharedLiveRefresher shares a single per-QueryClient CoalescedLiveRefresher across
 * AppLayout, OutboxPage, and run hooks so overlapping subscriptions coalesce into one
 * leading + trailing window per exact QueryKey and dispose only when the last consumer unmounts.
 */
export function acquireSharedLiveRefresher(
  client: QueryClient,
  windowMs = 1200,
): { refresher: CoalescedLiveRefresher; release: () => void } {
  let byWindow = sharedRefreshers.get(client);
  if (!byWindow) {
    byWindow = new Map();
    sharedRefreshers.set(client, byWindow);
  }
  let slot = byWindow.get(windowMs);
  if (!slot) {
    slot = { refresher: new CoalescedLiveRefresher(client, windowMs), refs: 0 };
    byWindow.set(windowMs, slot);
  }
  slot.refs += 1;
  let released = false;
  return {
    refresher: slot.refresher,
    release: () => {
      if (released) return;
      released = true;
      slot.refs -= 1;
      if (slot.refs <= 0) {
        slot.refresher.dispose();
        byWindow?.delete(windowMs);
      }
    },
  };
}
