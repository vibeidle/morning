import { queryOptions, useMutation, useQueries, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { client, errorMessage, isPlainObject, unwrap, type Channel, type Page, type Schemas } from "./api";
import { useSession, canWriteChannel } from "./auth";
import { channelOf, useEvents, type CloudEvent } from "./events";
import { refreshLive } from "./live-cache";
import { isLocalAgentChannelType } from "./local-agents";
import { readAllPages } from "./query";
import { scopeLabels } from "./scope-labels";

export const channelKeys = {
  all: () => ["channels"] as const,
  allIncludingDetached: () => ["channels", { includeDetached: true }] as const,
  sidebar: () => ["sidebar-channels"] as const,
  detailPrefix: () => ["channel"] as const,
  detail: (id: string) => ["channel", id] as const,
  access: (id: string) => ["channel-access", id] as const,
  directory: (id: string) => ["channel-directory", id] as const,
  toolsPrefix: () => ["channel-tools"] as const,
  tools: (id: string) => ["channel-tools", id] as const,
  tasks: (id: string) => ["channel-tasks", id] as const,
  contacts: (channelID: string) => ["contacts", channelID] as const,
  contactsList: (channelID: string, keyword: string) => ["contacts", channelID, keyword] as const,
  groups: (channelID: string) => ["groups", channelID] as const,
  groupsList: (channelID: string, keyword: string) => ["groups", channelID, keyword] as const,
  members: (channelID: string, groupID: string) => ["members", channelID, groupID] as const,
};

export const channelsKey = channelKeys.all();

/** channelKey identifies a single-Channel query with the same online status as the list. */
export const channelKey = channelKeys.detail;

export function channelToolsQuery(channelID: string) {
  return queryOptions({
    queryKey: channelKeys.tools(channelID),
    queryFn: () => unwrap<Schemas["http.ChannelToolSpecsResp"]>(client.GET("/api/v1/channels/{channelID}/tools", { params: { path: { channelID } } })),
  });
}

export function channelAccessQuery(channelID: string) {
  return queryOptions({
    queryKey: channelKeys.access(channelID),
    queryFn: () => unwrap<Schemas["http.ChannelAccessResp"]>(client.GET("/api/v1/channels/{channelID}/access", { params: { path: { channelID } } })),
  });
}

export function channelDirectoryQuery(channelID: string) {
  return queryOptions({
    queryKey: channelKeys.directory(channelID),
    queryFn: () => unwrap<Schemas["http.DirectoryStateResp"]>(client.GET("/api/v1/channels/{channelID}/directory", { params: { path: { channelID } } })),
  });
}

/** ChannelTraits derives UI capabilities strictly from exact standard tool declarations and local backup state. */
export type ChannelTraits = {
  toolsResolved: boolean;
  hasSessionList: boolean;
  hasMessageList: boolean;
  hasMessageSend: boolean;
  hasSyncPull: boolean;
  hasContactGet: boolean;
  hasGroupGet: boolean;
  hasBackup: boolean;
  hasSessions: boolean;
  hasMessages: boolean;
  hasDirectory: boolean;
  hasSync: boolean;
  supportsBackup: boolean;
};

/** hasMessageBackup reports whether the Channel has backup enabled or retains local backup copies. */
export function hasMessageBackup(channel?: Channel): boolean {
  if (!channel) return false;
  return Boolean(
    channel.messageBackupEnabled
    || (channel.messageBackup?.sessions ?? 0) > 0
    || (channel.messageBackup?.messageCount ?? 0) > 0,
  );
}

/** hasOfflineReadableHistory reports whether an offline Channel can still serve historical sessions/messages (local backup or online remote owner backup). */
export function hasOfflineReadableHistory(channel?: Channel): boolean {
  if (!channel) return false;
  if (channel.remote) {
    if (channel.source?.connectionState === "disconnected" || channel.source?.connectionState === "owner_offline") {
      return false;
    }
    return Boolean(channel.source?.historyReadable || channel.historyReadable);
  }
  return hasMessageBackup(channel);
}

/** deriveChannelTraits computes Channel UI traits solely from exact standard tool names and backup state. */
export function deriveChannelTraits(
  channel?: Channel,
  tools?: Schemas["http.ChannelToolSpecsResp"],
  toolsSuccess = false,
  toolsSettled = toolsSuccess,
): ChannelTraits {
  const hasBackup = hasMessageBackup(channel);
  const offlineReadableHistory = hasOfflineReadableHistory(channel);
  const online = Boolean(channel?.online);
  const toolsResolved = !online || toolsSuccess || toolsSettled;
  const names = new Set<string>();
  if (online && toolsSuccess && tools?.online !== false && !tools?.toolsError) {
    for (const item of tools?.items ?? []) {
      if (item.name) names.add(item.name);
    }
  }
  const hasSessionList = names.has("session.list");
  const hasMessageList = names.has("message.list");
  const hasMessageSend = names.has("message.send");
  const hasSyncPull = names.has("sync.pull");
  const hasContactGet = names.has("contact.get");
  const hasGroupGet = names.has("group.get");
  return {
    toolsResolved,
    hasSessionList,
    hasMessageList,
    hasMessageSend,
    hasSyncPull,
    hasContactGet,
    hasGroupGet,
    hasBackup,
    hasSessions: online ? hasSessionList : offlineReadableHistory,
    hasMessages: online ? hasMessageList : offlineReadableHistory,
    hasDirectory: hasSyncPull || hasContactGet || hasGroupGet,
    hasSync: hasSyncPull,
    supportsBackup: (hasSessionList && hasMessageList) || hasBackup,
  };
}

/** useChannelTraits reads one Channel's tool declarations when online (or when includeOffline is set) and derives its UI traits. */
export function useChannelTraits(channel?: Channel, options?: { includeOffline?: boolean }) {
  const toolsQuery = useQuery({
    ...channelToolsQuery(channel?.id ?? ""),
    enabled: Boolean(channel?.id && (channel?.online || options?.includeOffline)),
  });
  const toolsSettled = toolsQuery.isSuccess || toolsQuery.isError;
  const traits = useMemo(
    () => deriveChannelTraits(channel, toolsQuery.data, toolsQuery.isSuccess, toolsSettled),
    [channel, toolsQuery.data, toolsQuery.isSuccess, toolsSettled],
  );
  return { traits, toolsQuery };
}

/** useChannelsTraits derives UI traits for a list of Channels using shared per-Channel tool queries. */
export function useChannelsTraits(channels: Channel[]) {
  const results = useQueries({
    queries: channels.map((c) => ({
      ...channelToolsQuery(c.id),
      enabled: Boolean(c.id && c.online),
    })),
  });
  const traitsByID = useMemo(() => {
    const map = new Map<string, ChannelTraits>();
    channels.forEach((channel, index) => {
      const result = results[index];
      const toolsSuccess = Boolean(result?.isSuccess);
      const toolsSettled = toolsSuccess || Boolean(result?.isError);
      map.set(channel.id, deriveChannelTraits(channel, result?.data, toolsSuccess, toolsSettled));
    });
    return map;
  }, [channels, results]);
  const pending = channels.some((channel, index) => Boolean(channel.online && results[index]?.isPending));
  return { traitsByID, pending };
}

function scopeName(channel: Channel) {
  return channel.online === false ? null : channelLabel(channel, "");
}

function channelPage(queryClient: QueryClient) {
  return scopeLabels(queryClient).onPage((channel: Channel) => [channelKey(channel.id), scopeName(channel)]);
}

export function readChannel(queryClient: QueryClient, channelID: string) {
  return scopeLabels(queryClient).read(channelKey(channelID), unwrap<Channel>(client.GET("/api/v1/channels/{channelID}", { params: { path: { channelID } } })), scopeName);
}

export async function updateChannel(queryClient: QueryClient, channelID: string, body: Schemas["http.UpdateChannelReq"]) {
  const record = channelPage(queryClient);
  const updated = await unwrap<Channel>(client.PUT("/api/v1/channels/{channelID}", { params: { path: { channelID } }, body }));
  record([updated]);
  void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
  return updated;
}

export async function readChannels(queryClient: QueryClient, options?: { includeDetached?: boolean }) {
  const requestEpoch = getChannelDeleteGuardEpoch(queryClient);
  const includeDetached = options?.includeDetached ? true : undefined;
  const items = await readAllPages(
    after => unwrap<Page<Channel>>(client.GET("/api/v1/channels", { params: { query: { after, limit: 500, includeDetached } } })),
    channelPage(queryClient),
  );
  reconcileDeletedChannelsWithFreshList(queryClient, items, requestEpoch);
  return items;
}

/** useChannels reads every channel page; instances have few channels so one pass is enough. */
export function useChannels(enabled = true, options?: { includeDetached?: boolean }) {
  const includeDetached = Boolean(options?.includeDetached);
  return useQuery<Channel[]>({
    queryKey: includeDetached ? channelKeys.allIncludingDetached() : channelKeys.all(),
    enabled,
    refetchInterval: (query) => query.state.data?.some((c) => c.remote) ? 5000 : false,
    queryFn: ({ client: queryClient }) => readChannels(queryClient, { includeDetached }),
  });
}

function refreshDirectoryQueries(queryClient: QueryClient, event?: CloudEvent) {
  const channelID = event?.source.startsWith("/channels/")
    ? event.source.slice("/channels/".length).trim()
    : "";
  if (channelID) {
    refreshLive(queryClient, { queryKey: channelKeys.contacts(channelID) });
    refreshLive(queryClient, { queryKey: channelKeys.groups(channelID) });
    refreshLive(queryClient, { queryKey: ["members", channelID] });
  } else {
    refreshLive(queryClient, { queryKey: ["contacts"] });
    refreshLive(queryClient, { queryKey: ["groups"] });
    refreshLive(queryClient, { queryKey: ["members"] });
  }
  refreshLive(queryClient, { queryKey: ["directory"] });
  refreshLive(queryClient, { queryKey: ["directory-summary"] });
}

/** useDirectoryLive keeps standalone directory and summary views fresh on directory.updated and stream resyncs. */
export function useDirectoryLive() {
  const queryClient = useQueryClient();
  const refresh = useCallback(
    (event?: CloudEvent) => {
      refreshDirectoryQueries(queryClient, event);
    },
    [queryClient],
  );
  useEvents((event) => {
    if (event.type === "directory.updated") {
      refresh(event);
    }
  }, () => refresh());
}

export type RestoredChannelNotice = { name: string; channelID: string };

let currentRestoredNotice: RestoredChannelNotice | undefined;
const restoredNoticeListeners = new Set<() => void>();

export function setRestoredChannelNotice(notice?: RestoredChannelNotice): void {
  currentRestoredNotice = notice;
  for (const listener of restoredNoticeListeners) listener();
}

export function useRestoredChannelNotice(): RestoredChannelNotice | undefined {
  return useSyncExternalStore(
    (listener) => {
      restoredNoticeListeners.add(listener);
      return () => restoredNoticeListeners.delete(listener);
    },
    () => currentRestoredNotice,
    () => undefined,
  );
}

export type ChannelDeleteGuardState = "deleting" | "deleted" | null;

type ChannelDeleteGuardEntry = {
  state: Exclude<ChannelDeleteGuardState, null>;
  epoch: number;
};

type ChannelDeleteGuardStore = {
  epoch: number;
  states: Map<string, ChannelDeleteGuardEntry>;
  listeners: Set<() => void>;
};

const channelDeleteGuardStores = new WeakMap<QueryClient, ChannelDeleteGuardStore>();

function getChannelDeleteGuardStore(queryClient: QueryClient): ChannelDeleteGuardStore {
  let store = channelDeleteGuardStores.get(queryClient);
  if (!store) {
    store = { epoch: 0, states: new Map(), listeners: new Set() };
    channelDeleteGuardStores.set(queryClient, store);
  }
  return store;
}

function emitChannelDeleteGuardStore(store: ChannelDeleteGuardStore): void {
  for (const listener of store.listeners) listener();
}

export function getChannelDeleteGuardEpoch(queryClient: QueryClient): number {
  return getChannelDeleteGuardStore(queryClient).epoch;
}

export function markChannelDeleting(queryClient: QueryClient, channelID: string): void {
  if (!channelID) return;
  const store = getChannelDeleteGuardStore(queryClient);
  const existing = store.states.get(channelID);
  if (existing?.state === "deleted" || existing?.state === "deleting") return;
  store.epoch += 1;
  store.states.set(channelID, { state: "deleting", epoch: store.epoch });
  emitChannelDeleteGuardStore(store);
}

export function markChannelDeleted(queryClient: QueryClient, channelID: string): void {
  if (!channelID) return;
  const store = getChannelDeleteGuardStore(queryClient);
  if (store.states.get(channelID)?.state === "deleted") return;
  store.epoch += 1;
  store.states.set(channelID, { state: "deleted", epoch: store.epoch });
  emitChannelDeleteGuardStore(store);
}

export function clearChannelDeleteGuard(queryClient: QueryClient, channelID: string): void {
  if (!channelID) return;
  const store = getChannelDeleteGuardStore(queryClient);
  if (!store.states.has(channelID)) return;
  store.states.delete(channelID);
  emitChannelDeleteGuardStore(store);
}

export function releaseDeletedChannelGuardIfReAdmitted(
  queryClient: QueryClient,
  channelID: string,
  requestEpoch?: number,
): void {
  if (!channelID) return;
  const store = getChannelDeleteGuardStore(queryClient);
  const entry = store.states.get(channelID);
  if (!entry || entry.state !== "deleted") return;
  if (requestEpoch !== undefined && requestEpoch < entry.epoch) return;
  store.states.delete(channelID);
  emitChannelDeleteGuardStore(store);
}

export function reconcileDeletedChannelsWithFreshList(
  queryClient: QueryClient,
  channels: readonly Pick<Channel, "id">[],
  requestEpoch: number,
): void {
  const store = getChannelDeleteGuardStore(queryClient);
  if (store.states.size === 0) return;
  let changed = false;
  for (const ch of channels) {
    const entry = store.states.get(ch.id);
    if (entry && entry.state === "deleted" && requestEpoch >= entry.epoch) {
      store.states.delete(ch.id);
      changed = true;
    }
  }
  if (changed) emitChannelDeleteGuardStore(store);
}

function removedChannelIDFromEvent(event: CloudEvent): string {
  if (event.type !== "channel.removed") return "";
  if (isPlainObject(event.data) && typeof event.data.channelID === "string" && event.data.channelID) {
    return event.data.channelID;
  }
  return channelOf(event);
}

export function handleChannelRemovedEvent(queryClient: QueryClient, channelID: string): void {
  if (!channelID) return;
  markChannelDeleted(queryClient, channelID);
  void queryClient.cancelQueries({ queryKey: channelKeys.detail(channelID) });
  void queryClient.cancelQueries({ queryKey: channelKeys.directory(channelID) });
  void queryClient.cancelQueries({ queryKey: channelKeys.tools(channelID) });
  void queryClient.cancelQueries({ queryKey: ["disabled-remote-channel-lookup", channelID] });
  queryClient.removeQueries({ queryKey: channelKeys.detail(channelID), type: "inactive" });
  queryClient.removeQueries({ queryKey: channelKeys.directory(channelID), type: "inactive" });
  queryClient.removeQueries({ queryKey: channelKeys.tools(channelID), type: "inactive" });
  queryClient.removeQueries({ queryKey: ["disabled-remote-channel-lookup", channelID], type: "inactive" });
}

export function getChannelDeleteGuardState(queryClient: QueryClient, channelID: string): ChannelDeleteGuardState {
  if (!channelID) return null;
  return getChannelDeleteGuardStore(queryClient).states.get(channelID)?.state ?? null;
}

export function isChannelDeleteGuarded(queryClient: QueryClient, channelID: string): boolean {
  return getChannelDeleteGuardState(queryClient, channelID) !== null;
}

export function useChannelDeleteGuard(
  channelID?: string,
  options?: { onDeleted?: () => void },
): ChannelDeleteGuardState {
  const queryClient = useQueryClient();
  const store = getChannelDeleteGuardStore(queryClient);
  const onDeleted = options?.onDeleted;
  const state = useSyncExternalStore(
    (listener) => {
      store.listeners.add(listener);
      return () => {
        store.listeners.delete(listener);
      };
    },
    () => (channelID ? store.states.get(channelID)?.state ?? null : null),
    () => null,
  );
  useEffect(() => {
    if (state !== "deleted" || !channelID) return;
    queryClient.removeQueries({ queryKey: channelKeys.detail(channelID), type: "inactive" });
    queryClient.removeQueries({ queryKey: channelKeys.directory(channelID), type: "inactive" });
    queryClient.removeQueries({ queryKey: channelKeys.tools(channelID), type: "inactive" });
    queryClient.removeQueries({ queryKey: ["disabled-remote-channel-lookup", channelID], type: "inactive" });
    onDeleted?.();
  }, [channelID, onDeleted, queryClient, state]);
  return state;
}

export function invalidateDirectoryAndEntityCaches(
  queryClient: QueryClient,
  options?: { includeChannelDirectory?: boolean },
): void {
  void queryClient.invalidateQueries({ queryKey: ["directory"] });
  void queryClient.invalidateQueries({ queryKey: ["directory-summary"] });
  if (options?.includeChannelDirectory !== false) {
    void queryClient.invalidateQueries({
      queryKey: ["channel-directory"],
      predicate: (query) => {
        const id = typeof query.queryKey[1] === "string" ? query.queryKey[1] : "";
        return !id || !isChannelDeleteGuarded(queryClient, id);
      },
    });
  }
  void queryClient.invalidateQueries({ queryKey: ["composer-directory"] });
  void queryClient.invalidateQueries({ queryKey: ["identity-detail"] });
  void queryClient.invalidateQueries({ queryKey: ["identity-mention-detail"] });
  void queryClient.invalidateQueries({ queryKey: ["table-core-directory"] });
  void queryClient.invalidateQueries({ queryKey: ["identity"] });
  void queryClient.invalidateQueries({ queryKey: ["identities"] });
}

/** useSidebarChannels reads the full navigation channel list across all pages without mutating SourceScope label caches. */
export function useSidebarChannels() {
  const queryClient = useQueryClient();
  const refresh = useCallback(() => {
    refreshLive(queryClient, { queryKey: channelKeys.sidebar(), exact: true });
  }, [queryClient]);
  useEvents((event) => {
    const removedID = removedChannelIDFromEvent(event);
    if (removedID) {
      handleChannelRemovedEvent(queryClient, removedID);
      refresh();
      invalidateDirectoryAndEntityCaches(queryClient, { includeChannelDirectory: false });
      void queryClient.invalidateQueries({ queryKey: ["admin", "remotes"] });
      void queryClient.invalidateQueries({ queryKey: ["admin", "channel-claims"] });
      void queryClient.invalidateQueries({ queryKey: ["admin", "apikeys"] });
      void queryClient.invalidateQueries({ queryKey: ["admin", "apikeys-summary"] });
      return;
    }
    if (event.type === "directory.updated") {
      refreshDirectoryQueries(queryClient, event);
      return;
    }
    if (event.type === "remote.updated" && isPlainObject(event.data) && event.data.reason === "channel_restored") {
      const channelID = typeof event.data.channelID === "string" ? event.data.channelID : "";
      const name = typeof event.data.channelName === "string" ? event.data.channelName : channelID;
      if (channelID) {
        releaseDeletedChannelGuardIfReAdmitted(queryClient, channelID);
        setRestoredChannelNotice({ channelID, name });
      }
    }
    if (event.type.startsWith("channel.") || event.type.startsWith("remote.")) {
      refresh();
      if (event.type === "channel.directory.updated" || event.type === "channel.status" || event.type === "remote.updated") {
        invalidateDirectoryAndEntityCaches(queryClient);
      }
      if (event.type === "remote.updated") {
        void queryClient.invalidateQueries({ queryKey: ["admin", "remotes"] });
        void queryClient.invalidateQueries({ queryKey: ["admin", "channel-claims"] });
        void queryClient.invalidateQueries({ queryKey: ["admin", "apikeys"] });
        void queryClient.invalidateQueries({ queryKey: ["admin", "apikeys-summary"] });
      }
    }
  }, () => {
    refresh();
    invalidateDirectoryAndEntityCaches(queryClient);
    void queryClient.invalidateQueries({ queryKey: ["admin", "apikeys"] });
    void queryClient.invalidateQueries({ queryKey: ["admin", "apikeys-summary"] });
  });
  return useQuery<Channel[]>({
    queryKey: channelKeys.sidebar(),
    queryFn: async () => {
      const requestEpoch = getChannelDeleteGuardEpoch(queryClient);
      const items = await readAllPages((after) =>
        unwrap<Page<Channel>>(client.GET("/api/v1/channels", { params: { query: { after, limit: 500 } } })),
      );
      reconcileDeletedChannelsWithFreshList(queryClient, items, requestEpoch);
      return items;
    },
  });
}

/** channelSourceDeviceName returns the user-facing owning remote device label for a remote Channel. */
export function channelSourceDeviceName(channel?: Channel): string {
  if (!channel?.remote) return "";
  return channel.source?.ownerMorningName?.trim()
    || channel.morningName?.trim()
    || channel.source?.viaMorningName?.trim()
    || channel.morningID
    || "";
}

/** sortSidebarChannels orders enabled Channels in a flat list: local first, remote after, each sorted by display name. */
export function sortSidebarChannels(channels: readonly Channel[]): Channel[] {
  return channels
    .filter((channel) => !channel.disabled)
    .sort((a, b) => {
      const aRemote = a.remote ? 1 : 0;
      const bRemote = b.remote ? 1 : 0;
      if (aRemote !== bRemote) return aRemote - bRemote;
      const cmp = channelLabel(a).localeCompare(channelLabel(b), undefined, { numeric: true, sensitivity: "base" });
      return cmp !== 0 ? cmp : a.id.localeCompare(b.id);
    });
}

/** Only a successful, online tool declaration proves an external source is read-only. */
export function useReadOnlyChannels(channels: Channel[]) {
  const { user, isAdmin } = useSession();
  const external = channels;
  const tools = useQueries({
    queries: external.map((c) => ({
      ...channelToolsQuery(c.id),
      enabled: !!c.online,
    })),
  });
  if (!isAdmin) return new Set(external.filter((c, i) => !canWriteChannel(user, c.id) || !tools[i].isSuccess || !tools[i].data.items?.some((tool) => tool.name === "message.send")).map((c) => c.id));
  return new Set(external.filter((c, i) => c.online && tools[i].isSuccess && tools[i].data.online && !tools[i].data.toolsError && !tools[i].data.items?.some((tool) => tool.name === "message.send")).map((c) => c.id));
}

/**
 * useChannelsLive keeps the cached channel state current while a page is mounted. Presence is a
 * runtime fact that only the server publishes: `channel.status` fires when a source becomes ready,
 * disconnects or misses heartbeats, and a read already in flight when the socket opens cannot hold
 * what was published while the socket was closed. The list, Channel detail and tool queries are
 * refreshed together. Pages that already subscribe to presence need no second subscription.
 */
export function useChannelsLive() {
  const queryClient = useQueryClient();
  const refresh = useCallback(() => {
    const isUnguardedChannelQuery = (query: { queryKey: readonly unknown[] }) => {
      const id = typeof query.queryKey[1] === "string" ? query.queryKey[1] : "";
      return !id || !isChannelDeleteGuarded(queryClient, id);
    };
    refreshLive(queryClient, { queryKey: channelKeys.all() });
    refreshLive(queryClient, { queryKey: channelKeys.sidebar() });
    refreshLive(queryClient, { queryKey: channelKeys.detailPrefix(), predicate: isUnguardedChannelQuery });
    refreshLive(queryClient, { queryKey: channelKeys.toolsPrefix(), predicate: isUnguardedChannelQuery });
  }, [queryClient]);
  useEvents((event) => {
    const removedID = removedChannelIDFromEvent(event);
    if (removedID) {
      handleChannelRemovedEvent(queryClient, removedID);
      refreshLive(queryClient, { queryKey: channelKeys.all(), exact: true });
      refreshLive(queryClient, { queryKey: channelKeys.allIncludingDetached(), exact: true });
      refreshLive(queryClient, { queryKey: channelKeys.sidebar(), exact: true });
      invalidateDirectoryAndEntityCaches(queryClient, { includeChannelDirectory: false });
      void queryClient.invalidateQueries({ queryKey: ["admin", "channel-claims"] });
      void queryClient.invalidateQueries({ queryKey: ["admin", "remotes"] });
      return;
    }
    if (event.type === "directory.updated") {
      refreshDirectoryQueries(queryClient, event);
      return;
    }
    if (event.type === "remote.updated" && isPlainObject(event.data) && event.data.reason === "channel_restored") {
      const channelID = typeof event.data.channelID === "string" ? event.data.channelID : "";
      const name = typeof event.data.channelName === "string" ? event.data.channelName : channelID;
      if (channelID) {
        releaseDeletedChannelGuardIfReAdmitted(queryClient, channelID);
        setRestoredChannelNotice({ channelID, name });
      }
    }
    if (event.type.startsWith("channel.") || event.type === "remote.updated") {
      refresh();
      if (event.type === "channel.directory.updated" || event.type === "channel.status" || event.type === "remote.updated") {
        invalidateDirectoryAndEntityCaches(queryClient);
      }
      if (event.type === "remote.updated") {
        void queryClient.invalidateQueries({ queryKey: ["admin", "channel-claims"] });
        void queryClient.invalidateQueries({ queryKey: ["admin", "remotes"] });
      }
    }
  }, () => {
    refresh();
    invalidateDirectoryAndEntityCaches(queryClient);
  });
}

const SHA256_RE = /^[0-9a-f]{64}$/;

/** STANDARD_CHANNEL_TOOLS lists the standard protocol tool names separated from Channel extension tools. */
export const STANDARD_CHANNEL_TOOLS = new Set([
  "channel.info",
  "sync.pull",
  "contact.get",
  "group.get",
  "session.list",
  "session.get",
  "session.create",
  "session.cancel",
  "message.list",
  "message.get",
  "message.send",
  "message.estimate",
  "message.search",
  "subsession.get",
  "submessage.list",
  "file.resolve",
]);

/** hasCustomChannelView reports whether a Channel declares a valid bridge-v1 custom overview document. */
export function hasCustomChannelView(channel?: Channel): channel is Channel & {
  uiManifest: NonNullable<Channel["uiManifest"]> & {
    ui: NonNullable<NonNullable<Channel["uiManifest"]>["ui"]>;
  };
} {
  const ui = channel?.uiManifest?.ui;
  return Boolean(
    ui
    && ui.bridge === 1
    && typeof ui.sha256 === "string"
    && SHA256_RE.test(ui.sha256)
    && typeof ui.document === "string"
    && ui.document.length > 0,
  );
}

export type ChannelNavMode = "sessions" | "directory";

export type ChannelViewSection =
  | { id: "overview"; kind: "builtin" }
  | { id: "directory"; kind: "directory" };

/**
 * ChannelViewState separates custom-UI external Channels from built-in / fallback Channels at the type level.
 * Custom surfaces own the full canvas below the 44 px host topbar and never carry host 2nd-level sidebar fields.
 */
export type ChannelViewState =
  | {
      surface: "custom";
      pending: false;
      hasCustomOverview: true;
    }
  | {
      surface: "builtin";
      pending: boolean;
      sessionList: "pending" | "visible" | "hidden";
      modes: ChannelNavMode[];
      showSubnav: boolean;
      showSwitcher: boolean;
      sections: ChannelViewSection[];
      hasCustomOverview: false;
      directoryPending: boolean;
    };

/** deriveDirectoryCapabilities decides whether contacts and/or groups sections are shown for a Channel. */
export function deriveDirectoryCapabilities(traits: ChannelTraits) {
  const showContacts = traits.hasSyncPull || traits.hasContactGet || !traits.hasGroupGet;
  const showGroups = traits.hasSyncPull || traits.hasGroupGet || !traits.hasContactGet;
  return { showContacts, showGroups };
}

/**
 * deriveChannelView derives the Channel View state strictly from Channel metadata and tool traits,
 * returning a custom surface immediately for external Channels declaring ui.manifest.ui and keeping
 * S0 (loading), S1 (tools pending), and S2 (resolved) distinct for built-in and fallback surfaces.
 */
export function deriveChannelView(channel: Channel | undefined, traits: ChannelTraits): ChannelViewState {
  if (!channel) {
    return {
      surface: "builtin",
      pending: true,
      sessionList: "pending",
      modes: [],
      showSubnav: false,
      showSwitcher: false,
      sections: [],
      hasCustomOverview: false,
      directoryPending: false,
    };
  }
  if (!isLocalAgentChannelType(channel.type) && hasCustomChannelView(channel)) {
    return {
      surface: "custom",
      pending: false,
      hasCustomOverview: true,
    };
  }
  const overviewSection: ChannelViewSection = { id: "overview", kind: "builtin" };
  if (channel.online && !traits.toolsResolved) {
    return {
      surface: "builtin",
      pending: false,
      sessionList: "pending",
      modes: [],
      showSubnav: false,
      showSwitcher: false,
      sections: [overviewSection],
      hasCustomOverview: false,
      directoryPending: true,
    };
  }
  const modes: ChannelNavMode[] = [];
  if (traits.hasSessions) modes.push("sessions");
  if (traits.hasDirectory) modes.push("directory");
  const sections: ChannelViewSection[] = [overviewSection];
  if (traits.hasDirectory) sections.push({ id: "directory", kind: "directory" });
  return {
    surface: "builtin",
    pending: false,
    sessionList: traits.hasSessions ? "visible" : "hidden",
    modes,
    showSubnav: modes.length > 0,
    showSwitcher: modes.length >= 2,
    sections,
    hasCustomOverview: false,
    directoryPending: false,
  };
}

/**
 * channelNavMode derives the active Channel 2nd-level sidebar mode strictly from URL location and derived view capabilities.
 * It never mutates the URL; custom surfaces have no host 2nd-level sidebar and return "sessions".
 */
export function channelNavMode(
  pathname: string,
  search: { tab?: string },
  view: ChannelViewState,
): ChannelNavMode {
  if (view.surface === "custom") return "sessions";
  if (pathname.startsWith("/chat/")) return "sessions";
  if (search.tab === "directory" && view.modes.includes("directory")) return "directory";
  if (view.modes.length === 1) return view.modes[0];
  return "sessions";
}

/** useChannelSyncMutation triggers a full Channel directory sync and invalidates cached contacts and groups. */
export function useChannelSyncMutation(channelID: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () =>
      unwrap<Schemas["http.SyncResp"]>(
        client.POST("/api/v1/channels/{channelID}/sync", {
          params: { path: { channelID } },
          body: { refresh: true },
        }),
      ),
    onSuccess: (r) => {
      toast.success(liveCopy(() => formatMessage(channelsText.syncedRecords, { count: r.items ?? 0 })));
      void queryClient.invalidateQueries({ queryKey: channelKeys.contacts(channelID) });
      void queryClient.invalidateQueries({ queryKey: channelKeys.groups(channelID) });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });
}

/** channelLabel shows the local reference followed by the source nickname. */
export function channelLabel(c?: Channel, fallback?: string): string {
  if (!c) return fallback ?? "";
  if (fallback !== undefined && !c.alias && !c.name) return c.displayName || fallback;
  if (!c.alias && c.displayName && (!c.name || c.name === c.accountID || c.name === c.id)) return c.displayName;
  const name = c.alias || c.name || c.accountID || c.id;
  return c.displayName && c.displayName !== name ? `${name} · ${c.displayName}` : name;
}
