import { hashKey, type QueryClient, type QueryKey } from "@tanstack/react-query";
import { ApiError, type Principal } from "./api";
import { meKey } from "./auth";

type Label = string | null;
type Entry = readonly [QueryKey, Label];
export type ScopeLabelLookup = (key: QueryKey) => Label | undefined;
export const sessionKey = (channelID: string, sessionID: string) => ["session", channelID, sessionID] as const;

function createScopeLabels(client: QueryClient) {
  let labels = new Map<string, Label>();
  const listeners = new Set<() => void>();
  const notify = () => listeners.forEach(listener => listener());
  let principal = client.getQueryData<Principal | null>(meKey);
  client.getQueryCache().subscribe(({ query }) => {
    if (query.queryKey[0] !== meKey[0]) return;
    const next = client.getQueryData<Principal | null>(meKey);
    if (next?.kind !== principal?.kind || next?.apiKeyID !== principal?.apiKeyID) {
      labels = new Map();
      notify();
    }
    principal = next;
  });

  function writer() {
    const owner = labels;
    return (entries: Entry[]) => {
      if (owner !== labels || !entries.length) return;
      for (const [key, name] of entries) labels.set(hashKey(key), name);
      notify();
    };
  }

  return {
    lookup: (key: QueryKey) => labels.get(hashKey(key)),
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    onPage<T>(entry: (item: T) => Entry) {
      const record = writer();
      return (items: T[]) => record(items.map(entry));
    },
    async read<T>(key: QueryKey, request: Promise<T>, name: (item: T) => Label) {
      const record = writer();
      try {
        const item = await request;
        record([[key, name(item)]]);
        return item;
      } catch (error) {
        if (error instanceof ApiError && (error.status === 403 || error.status === 404)) record([[key, null]]);
        throw error;
      }
    },
  };
}

const stores = new WeakMap<QueryClient, ReturnType<typeof createScopeLabels>>();

export function scopeLabels(client: QueryClient) {
  let store = stores.get(client);
  if (!store) {
    store = createScopeLabels(client);
    stores.set(client, store);
  }
  return store;
}
